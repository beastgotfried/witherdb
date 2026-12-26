"""Parse stdin source snapshots with the standard library, never import them."""
import ast
import json
import re
import sys


def extract(source):
    text = source["text"]
    bom = 3 if text.startswith("\ufeff") else 0
    if bom:
        text = text[1:]
    starts = [bom]
    for ending in re.finditer(rb"\r\n|\r|\n", text.encode("utf-8")):
        starts.append(bom + ending.end())
    out = {"partial": False, "declarations": [], "imports": [], "dependencies": [], "exports": []}
    try:
        tree = ast.parse(text, filename="<source>", type_comments=True)
    except (SyntaxError, ValueError, RecursionError, MemoryError):
        out["partial"] = True
        return out

    def pos(line, col):
        return {"line": line, "column": col + 1 + (bom if line == 1 else 0), "offset": starts[line - 1] + col}

    explicit = None
    for node in tree.body:
        if isinstance(node, ast.Assign) and any(isinstance(t, ast.Name) and t.id == "__all__" for t in node.targets):
            if isinstance(node.value, (ast.List, ast.Tuple)) and all(isinstance(v, ast.Constant) and isinstance(v.value, str) for v in node.value.elts):
                explicit = [v.value for v in node.value.elts]

    def add(node, name, kind, top, visible=True):
        if len(out["declarations"]) >= 10000:
            out["partial"] = True
            return
        start = node
        if getattr(node, "decorator_list", None):
            start = node.decorator_list[0]
        col = start.col_offset - (1 if start is not node else 0)
        exported = visible and (name in explicit if explicit is not None and top else not name.rsplit(".", 1)[-1].startswith("_"))
        out["declarations"].append({"name": name, "kind": kind, "start": pos(start.lineno, max(0, col)), "end": pos(node.end_lineno, node.end_col_offset), "exported": exported})
        if exported and top:
            out["exports"].append(name)

    def bindings(node):
        if isinstance(node, ast.Name):
            return [node.id]
        if isinstance(node, (ast.Tuple, ast.List)):
            return [name for child in node.elts for name in bindings(child)]
        return []

    def visit(node, scope="", owner="module"):
        if isinstance(node, (ast.FunctionDef, ast.AsyncFunctionDef, ast.ClassDef)):
            name = scope + node.name
            is_class = isinstance(node, ast.ClassDef)
            add(node, name, "class" if is_class else ("method" if owner == "class" else "func"), not scope, owner != "func")
            for child in node.body:
                visit(child, name + ".", "class" if is_class else "func")
            return
        if isinstance(node, (ast.Assign, ast.AnnAssign)) and owner != "func":
            targets = node.targets if isinstance(node, ast.Assign) else [node.target]
            for target in targets:
                for name in bindings(target):
                    add(node, scope + name, "var", not scope)
        if isinstance(node, ast.Import):
            for alias in node.names:
                out["imports"].append(alias.name)
                out["dependencies"].append({"module": alias.name})
        if isinstance(node, ast.ImportFrom):
            module = "." * node.level + (node.module or "")
            out["imports"].append(module)
            out["dependencies"].append({"module": module, "names": [a.name for a in node.names]})
        for child in ast.iter_child_nodes(node):
            visit(child, scope, owner)

    try:
        visit(tree)
    except (RecursionError, MemoryError):
        out["partial"] = True
    if explicit is not None:
        out["exports"] = explicit
    return out


for source in json.load(sys.stdin):
    print(json.dumps({"key": source["key"], "facts": extract(source)}, ensure_ascii=True), flush=True)
