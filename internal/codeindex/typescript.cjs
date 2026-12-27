// Only the explicitly selected trusted compiler is loaded. Source is parsed,
// never evaluated; no tsconfig, package, plugin, loader, or module resolution runs.
const ts = require(process.argv[1]);
const fs = require('node:fs');
const sources = JSON.parse(fs.readFileSync(0, 'utf8'));
for (const source of sources) {
    const text = source.text;
    const tree = ts.createSourceFile(source.tsx ? 'source.tsx' : 'source.ts', text, ts.ScriptTarget.Latest, true,
        source.tsx ? ts.ScriptKind.TSX : ts.ScriptKind.TS);
    const out = {partial: tree.parseDiagnostics.length > 0, declarations: [], imports: [], exports: [], signals: []};
    const signals = new Set();
    const calls = new Map([
        ['fetch', 'fetch'], ['createServer', 'http-server'],
        ['rename', 'rename'], ['renameSync', 'rename'],
        ['writeFile', 'file-write'], ['writeFileSync', 'file-write'],
        ['copyFile', 'file-copy'], ['copyFileSync', 'file-copy'],
        ['link', 'file-link'], ['linkSync', 'file-link'],
        ['fsync', 'file-sync'], ['fsyncSync', 'file-sync'],
        ['unlink', 'file-remove'], ['unlinkSync', 'file-remove'], ['rm', 'file-remove'], ['rmSync', 'file-remove'],
        ['readFile', 'file-read'], ['readFileSync', 'file-read'],
        ['mkdir', 'mkdir'], ['mkdirSync', 'mkdir'],
    ]);
    const unwrap = n => {
        while (ts.isParenthesizedExpression(n) || ts.isAsExpression(n) || ts.isTypeAssertionExpression(n) || ts.isNonNullExpression(n) || ts.isSatisfiesExpression(n)) n = n.expression;
        return n;
    };
    const member = n => {
        n = unwrap(n);
        if (ts.isIdentifier(n)) return n.text;
        if (ts.isPropertyAccessExpression(n)) return n.name.text;
        if (ts.isElementAccessExpression(n) && n.argumentExpression && ts.isStringLiteral(n.argumentExpression)) return n.argumentExpression.text;
        return '';
    };
    const receiver = n => {
        n = unwrap(n);
        return ts.isPropertyAccessExpression(n) || ts.isElementAccessExpression(n) ? unwrap(n.expression) : undefined;
    };
    // TypeScript uses UTF-16 offsets; the public index uses UTF-8 byte offsets.
    const byteOffsets = new Uint32Array(text.length + 1);
    let bytes = 0;
    for (let i = 0; i < text.length;) {
        const cp = text.codePointAt(i);
        byteOffsets[i] = bytes;
        if (cp > 0xffff) byteOffsets[i + 1] = bytes;
        bytes += cp <= 0x7f ? 1 : cp <= 0x7ff ? 2 : cp <= 0xffff ? 3 : 4;
        i += cp > 0xffff ? 2 : 1;
        byteOffsets[i] = bytes;
    }
    const pos = n => {
        const lc = tree.getLineAndCharacterOfPosition(n);
        const start = tree.getPositionOfLineAndCharacter(lc.line, 0);
        return {line: lc.line + 1, column: byteOffsets[n] - byteOffsets[start] + 1, offset: byteOffsets[n]};
    };
    const nameOf = n => n && (ts.isIdentifier(n) || ts.isPrivateIdentifier(n) || ts.isStringLiteral(n) || ts.isNumericLiteral(n)) ? n.text : '';
    const exported = n => !!n.modifiers?.some(m => m.kind === ts.SyntaxKind.ExportKeyword || m.kind === ts.SyntaxKind.DefaultKeyword);
    const add = (n, name, kind, exp) => {
        if (!name) return;
        if (out.declarations.length >= 10000) { out.partial = true; return; }
        out.declarations.push({name, kind, start: pos(n.getStart(tree)), end: pos(n.end), exported: exp});
        if (exp) out.exports.push(name);
    };
    const bindingNames = n => ts.isIdentifier(n) ? [n.text] : (ts.isObjectBindingPattern(n) || ts.isArrayBindingPattern(n))
        ? n.elements.flatMap(e => ts.isBindingElement(e) ? bindingNames(e.name) : []) : [];
    function visit(n, scope = '', owner = '', ambient = false) {
        ambient = ambient || ts.isInterfaceDeclaration(n) || ts.isTypeAliasDeclaration(n) ||
            !!n.modifiers?.some(m => m.kind === ts.SyntaxKind.DeclareKeyword);
        if (!ambient && !ts.isTypeNode(n)) {
            if (ts.isCallExpression(n)) {
                const name = member(n.expression), object = receiver(n.expression);
                if (calls.has(name)) signals.add(calls.get(name));
                if (name === 'use' && object && member(object) === 'middlewares' && receiver(object)) signals.add('middleware');
                if (name === 'parse' && object && member(object) === 'JSON') signals.add('json-parse');
            }
            if (ts.isNewExpression(n) && member(n.expression) === 'XMLHttpRequest') signals.add('xhr');
        }
        if ((ts.isImportDeclaration(n) || ts.isExportDeclaration(n)) && n.moduleSpecifier && ts.isStringLiteral(n.moduleSpecifier))
            out.imports.push(n.moduleSpecifier.text);
        if (ts.isImportTypeNode(n)) {
            if (ts.isLiteralTypeNode(n.argument) && ts.isStringLiteral(n.argument.literal))
                out.imports.push(n.argument.literal.text);
            else out.partial = true;
        }
        if (ts.isImportEqualsDeclaration(n) && ts.isExternalModuleReference(n.moduleReference) && n.moduleReference.expression && ts.isStringLiteral(n.moduleReference.expression))
            out.imports.push(n.moduleReference.expression.text);
        if (ts.isCallExpression(n) && n.arguments.length === 1 && ts.isStringLiteral(n.arguments[0]) &&
            (n.expression.kind === ts.SyntaxKind.ImportKeyword || ts.isIdentifier(n.expression) && n.expression.text === 'require'))
            out.imports.push(n.arguments[0].text);
        if (ts.isExportDeclaration(n) && n.exportClause && ts.isNamedExports(n.exportClause))
            out.exports.push(...n.exportClause.elements.map(e => e.name.text));
        if (ts.isExportAssignment(n)) out.exports.push('default');
        if (n.modifiers?.some(m => m.kind === ts.SyntaxKind.DefaultKeyword)) out.exports.push('default');
        let kind = '', name = nameOf(n.name), nextOwner = owner;
        if (ts.isClassDeclaration(n) || ts.isClassExpression(n)) {kind = 'class'; nextOwner = 'class';}
        else if (ts.isInterfaceDeclaration(n)) {kind = 'interface'; nextOwner = 'class';}
        else if (ts.isFunctionDeclaration(n)) {kind = 'func'; nextOwner = 'func';}
        else if (ts.isMethodDeclaration(n) || ts.isMethodSignature(n) || ts.isGetAccessorDeclaration(n) || ts.isSetAccessorDeclaration(n)) {kind = 'method'; nextOwner = 'func';}
        else if (ts.isConstructorDeclaration(n)) {kind = 'method'; name = 'constructor'; nextOwner = 'func';}
        else if (ts.isTypeAliasDeclaration(n)) kind = 'type';
        else if (ts.isEnumDeclaration(n)) kind = 'enum';
        else if (ts.isModuleDeclaration(n)) kind = 'namespace';
        else if (ts.isPropertyDeclaration(n) || ts.isPropertySignature(n)) kind = 'property';
        if (kind) {
            if (!name && n.modifiers?.some(m => m.kind === ts.SyntaxKind.DefaultKeyword)) name = 'default';
            if (name) add(n, scope + name, kind, exported(n) || owner === 'class' && !name.startsWith('#') && !n.modifiers?.some(m => m.kind === ts.SyntaxKind.PrivateKeyword || m.kind === ts.SyntaxKind.ProtectedKeyword));
            if (name) scope += name + '.';
        }
        if (ts.isVariableStatement(n) && owner !== 'func') {
            for (const d of n.declarationList.declarations) {
                const callable = d.initializer && (ts.isArrowFunction(d.initializer) || ts.isFunctionExpression(d.initializer));
                for (const name of bindingNames(d.name)) add(n, scope + name, callable ? 'func' : 'var', exported(n));
                if (callable) {
                    ts.forEachChild(d.initializer, child => visit(child, scope + (nameOf(d.name) || 'anonymous') + '.', 'func', ambient));
                } else ts.forEachChild(d, child => visit(child, scope, owner, ambient));
            }
            return;
        }
        if (ts.isArrowFunction(n) || ts.isFunctionExpression(n)) nextOwner = 'func';
        ts.forEachChild(n, child => visit(child, scope, nextOwner, ambient || ts.isTypeNode(n)));
    }
    visit(tree);
    out.signals = [...signals].sort();
    for (const d of out.declarations) if (out.exports.includes(d.name)) d.exported = true;
    process.stdout.write(JSON.stringify({key: source.key, facts: out}) + '\n');
}
