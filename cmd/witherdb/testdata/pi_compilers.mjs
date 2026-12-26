import assert from 'node:assert/strict';
import { spawnSync } from 'node:child_process';
import { subscribe } from 'node:diagnostics_channel';
import { mkdirSync, readFileSync, writeFileSync } from 'node:fs';
import { join } from 'node:path';
import { pathToFileURL } from 'node:url';

// Observe the actual native shell, not just a denial or a missing result callback.
const shells = [];
subscribe('child_process', ({ process: child }) => {
    child.once('spawn', () => {
        if (child.spawnfile === '/bin/bash') shells.push(child.spawnargs.at(-1));
    });
});
globalThis.fetch = () => { throw Error('This test must not make provider calls'); };
const root = process.cwd();
const sdkDir = process.env.WITHERDB_PI_SDK;
const sdk = await import(pathToFileURL(join(sdkDir, 'dist/index.js')));
const ai = await import(pathToFileURL(join(sdkDir, 'node_modules/@earendil-works/pi-ai/dist/index.js')));
const { default: extension } = await import(pathToFileURL(join(root, 'generated.mjs')));
assert.equal(JSON.parse(readFileSync(join(sdkDir, 'package.json'), 'utf8')).version, '1.10.0');
const modelRuntime = await sdk.ModelRuntime.create({ credentials: new ai.InMemoryCredentialStore(), modelsPath: null,
    modelsStorePath: join(root, 'catalog'), allowModelNetwork: false, refreshOnCreate: false });
const model = modelRuntime.getModels().find(m => !m.reasoning);
modelRuntime.hasConfiguredAuth = () => true;
const settingsManager = sdk.SettingsManager.inMemory({shellPath: '/bin/bash', retry: {enabled: false}, compaction: {enabled: false}});
function cli(cwd, ...args) {
    const result = spawnSync(process.env.WITHER_BIN, args, {cwd, encoding: 'utf8', timeout: 15000});
    assert.equal(result.status, 0, `${args[0]} failed: ${result.stderr}`);
    return JSON.parse(result.stdout);
}
async function start(cwd, name) {
    const agentDir = join(root, name);
    mkdirSync(agentDir);
    const errors = [], results = [], contexts = [];
    const resourceLoader = new sdk.DefaultResourceLoader({cwd, agentDir, settingsManager, noSkills: true,
        noContextFiles: true, noThemes: true, noExtensions: true, noPromptTemplates: true, systemPrompt: 'Local fixture',
        extensionFactories: [extension, pi => { pi.on('tool_result', e => {results.push(e);}); }]});
    await resourceLoader.reload();
    const options = {cwd, agentDir, settingsManager, modelRuntime, model, resourceLoader, tools: ['bash'],
        sessionManager: sdk.SessionManager.inMemory(cwd), thinkingLevel: 'off'};
    const {session} = await sdk.createAgentSession(options);
    const runtime = new sdk.AgentSessionRuntime(session, {...options, diagnostics: []}, async () => {throw Error('No replacement');});
    let next, id = 0;
    session.agent.streamFunction = (selected, context) => {
        const command = next;
        next = undefined;
        if (!command) contexts.push(context.messages.findLast(m => m.role === 'toolResult'));
        const message = {role: 'assistant', content: command ? [{type:'toolCall', id: `tool-${++id}`, name:'bash', arguments:command}] : [{type:'text', text:'Done'}],
            api:selected.api, provider:selected.provider, model:selected.id, stopReason:command?'toolUse':'stop', timestamp:Date.now(),
            usage:{input:0,output:0,cacheRead:0,cacheWrite:0,totalTokens:0,cost:{input:0,output:0,cacheRead:0,cacheWrite:0,total:0}}};
        const stream = ai.createAssistantMessageEventStream();
        queueMicrotask(() => {stream.push({type:'done',reason:message.stopReason,message});stream.end();});
        return stream;
    };
    await session.bindExtensions({onError: e => errors.push(e.event)});
    const branch = cli(cwd,'session','list').find(s=>s.session_id===session.sessionManager.getSessionId()).branch;
    return {close: () => runtime.dispose(), branch, async check(command, expected, code, verified=true, timeout) {
        const before = shells.length, posts = results.length;
        next = timeout ? {command,timeout} : {command};
        await session.prompt('Check the local fixture.');
        assert.deepEqual(errors, []);
        const last = contexts.at(-1);
        const text = last.content.map(c=>c.text).join('\n');
        const pre = cli(cwd,'events','--branch',branch,'--limit','30').find(e=>e.type==='pre_tool').payload;
        const denied = expected === 'hard_block';
        console.log(name,command,pre.decision,'shells',shells.length-before,'status',results.length===posts?'none':results.at(-1).structuredContent?.exit_code);
        assert.equal(pre.decision,expected,text.slice(-350));
        assert.deepEqual(shells.slice(before),denied?[]:[command]);
        assert.equal(results.length-posts,denied?0:1);
        if (denied) {
            assert.equal(last.isError,true);
            assert.match(text,/Verified Pi failure/);
            assert.ok(text.includes(pre.receipt_id));
        } else {
            assert.equal(results.at(-1).structuredContent?.exit_code,code);
            if (code && verified) assert.match(text,/Confirmed compile failure/);
            if (!verified) assert.doesNotMatch(text,/Confirmed compile failure/);
            if (expected==='soft_warn') {
                assert.match(text,/Prior failure/);
                assert.equal(last.content.filter(c=>c.text?.startsWith('[witherDB]')).length,1);
            }
        }
        return {...pre,text};
    }};
}

const cases = [
    ['go','go build ./...',{'go.mod':'module example.test/local\n\ngo 1.23\n','main.go':'package local\nfunc Start(){ RefreshToken() }\n'},'repair.go','package local\nfunc RefreshToken() {}\n',1],
    ['gofmt','gofmt -l server.go',{'server.go':'package test\nfunc Broken( {\n'},'server.go','package test\nfunc Repaired() {}\n',2],
    ['go-test','go test ./...',{'go.mod':'module example.test/local\n\ngo 1.23\n','main.go':'package local\nfunc Start(){ connection() }\n'},'repair.go','package local\nfunc connection() {}\n',1],
    ['python','python3 -I -S -B -m py_compile main.py',{'main.py':'def broken(:\n    pass\n'},'main.py','def repaired():\n    pass\n',1],
    ['ts','tsc --noEmit',{'tsconfig.json':'{"compilerOptions":{"jsx":"preserve","strict":true},"include":["*.tsx","*.ts"]}',
        'view.tsx':'import { value } from "./value";\nexport const label: string = value;\n','value.ts':'export const value = 42;\n'},'value.ts','export const value = "42";\n',2],
];
const goVersion = spawnSync('go', ['version'], {encoding:'utf8'}).stdout.match(/go1\.(\d+)/);
if (goVersion && Number(goVersion[1]) >= 25) {
    cases.push(['go-json','go test -json ./...',{'go.mod':'module example.test/local\n\ngo 1.23\n','main.go':'package local\nfunc Start(){ RefreshToken() }\n','main_test.go':'package local\n'},'repair.go','package local\nfunc RefreshToken() {}\n',1]);
}
for(const [lang,cmd,files,target,repair,code] of cases) {
    const cwd = join(root,lang);
    mkdirSync(cwd);
    for (const [file,source] of Object.entries(files)) writeFileSync(join(cwd,file),source);
    cli(cwd,'project','add','.');
    const a=await start(cwd,lang+'-owner'), b=await start(cwd,lang+'-peer');
    try {
        const first=await a.check(cmd,'allow',code);
        assert.ok(first.state_fp);
        const own=await a.check(cmd,'hard_block');
        const peer=await b.check(cmd,'hard_block');
        assert.equal(own.receipt_id,first.attempt);
        assert.equal(peer.receipt_id,first.attempt);
        assert.equal(own.state_fp,peer.state_fp);
        writeFileSync(join(cwd,target),repair);
        const repaired=await b.check(cmd,'allow',0);
        assert.notEqual(repaired.state_fp,first.state_fp);
        assert.ok(repaired.state_fp);
        const post = cli(cwd,'events','--branch',b.branch,'--limit','10').find(e=>e.type==='tool_result').payload;
        assert.equal(post.paired,true,lang+' repair did not pair');
        assert.equal(post.result,'succeeded');
    } finally {await a.close();await b.close();}
}
const external = join(root, 'external');
mkdirSync(external);
writeFileSync(join(external,'main.ts'), '/// <reference preserve="true" path="../outside.d.ts" />\nconst n: number = outside;\n');
writeFileSync(join(external,'tsconfig.json'), '{}');
writeFileSync(join(root,'outside.d.ts'),'declare const outside: string;\n');
cli(external,'project','add','.');
const x=await start(external,'external-owner');
try {
    const first=await x.check('tsc --noEmit','allow',2,false);
    assert.equal(first.state_fp,'');
    writeFileSync(join(root,'outside.d.ts'),'declare const outside: number;\n');
    await x.check('tsc --noEmit','soft_warn',0,false);
    await x.check('sleep 0','allow',0,false);
    await x.check('sleep 0','allow',0,false);
} finally { await x.close(); }
const work=join(root,'guidance');
mkdirSync(work);
writeFileSync(join(work,'package.json'),JSON.stringify({scripts:{
    test:'node empty.cjs',build:'tsc --noEmit',submit:'node submit.cjs'
}}));
writeFileSync(join(work,'tsconfig.json'),'{"files":["main.ts"]}');
writeFileSync(join(work,'main.ts'),'const n:number="wrong";');
writeFileSync(join(work,'empty.cjs'),'console.error("No test files found, exiting with code 1");process.exit(1);');
writeFileSync(join(work,'submit.cjs'),'const fs=require("node:fs");const outside="../attempted";if(!fs.existsSync(outside)){fs.writeFileSync(outside,"yes");process.exit(1)}');
cli(work,'project','add','.');
const owner=await start(work,'guidance-owner'),peer=await start(work,'guidance-peer');
try {
    const cmd='cd . && npm run submit';
    const initial=await owner.check(cmd,'allow',1,false);
    assert.match(initial.text,/\[witherDB\] Observed .*submit.*Receipt:/);
    assert.equal(initial.state_fp,'');
    await peer.check(cmd,'allow',0,false);
    await owner.check('npm run build','allow',2,false);
    await owner.check(cmd,'soft_warn',0,false);
    await owner.check(cmd,'allow',0,false);
    writeFileSync(join(work,'main.ts'),'const n:number=2;');
    await owner.check('npm run build','allow',0,false);
    const empty=await owner.check('npm test','allow',1,false);
    assert.match(empty.text,/\[witherDB\].*No test files found\. Check test discovery/);
    await owner.check('npm test','soft_warn',1,false);
    const delay='sleep 3';
    const timed=await owner.check(delay,'allow',undefined,false,1);
    assert.match(timed.text,/\[witherDB\].*timed out/);
    await owner.check(delay,'soft_warn',undefined,false,1);
    const results=cli(work,'events','--branch',owner.branch,'--limit','50').filter(e=>e.type==='tool_result');
    assert.equal(results.filter(e=>e.payload.failure_class==='timeout' && e.payload.exit_code===null).length,2);
    assert.equal(results.filter(e=>e.payload.failure_class==='empty_suite').length,2);
    assert.ok(results.every(e=>!e.payload.paired));
} finally {await owner.close();await peer.close();}
const stats=cli(root,'daemon','stats');
assert.equal(stats.live_leases,0);
assert.equal(stats.degraded+stats.overloaded,0);
assert.equal(stats.hard_blocks,2*cases.length);
assert.equal(stats.observed,2*cases.length+14);
assert.equal(stats.soft_warnings,4);
