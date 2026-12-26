"""Recognize a small closed set of local assertions. Never import project code."""

import ast
import json
import pathlib
import sys


def require(condition):
    if not condition:
        raise SystemExit(1)


def dotted(node):
    if isinstance(node, ast.Name):
        return node.id
    if isinstance(node, ast.Attribute):
        return dotted(node.value) + "." + node.attr
    return ""


def local_file(node):
    require(isinstance(node, ast.Constant) and isinstance(node.value, str))
    path = pathlib.PurePosixPath(node.value)
    require(path.parts and not path.is_absolute() and ".." not in path.parts)
    require(".git" not in node.value.lower() and "\\" not in node.value)


def expression(node):
    if isinstance(node, ast.Constant):
        return
    if isinstance(node, (ast.Compare, ast.BinOp, ast.UnaryOp, ast.BoolOp)):
        for child in ast.iter_child_nodes(node):
            if isinstance(child, ast.expr):
                expression(child)
        return
    require(isinstance(node, ast.Call) and not node.keywords)
    if dotted(node.func) in {"int", "float", "str", "len", "abs"}:
        require(len(node.args) == 1)
        expression(node.args[0])
        return
    require(isinstance(node.func, ast.Attribute) and not node.args)
    source = node.func.value
    require(isinstance(source, ast.Call) and not source.keywords and len(source.args) == 1)
    require((dotted(source.func), node.func.attr) in {
        ("Path", "read_text"), ("Path", "read_bytes"), ("open", "read")
    })
    local_file(source.args[0])


def check_test(statement):
    if isinstance(statement, ast.FunctionDef):
        require(statement.name.startswith("test_") and not statement.decorator_list)
        require(not statement.returns and not list(ast.iter_child_nodes(statement.args)))
        for item in statement.body:
            require(isinstance(item, ast.Assert))
            check_test(item)
    else:
        require(isinstance(statement, ast.Assert) and not statement.msg)
        expression(statement.test)


def check_observers(module):
    # Permit write-only session telemetry. Never treat a fixture, a custom test
    # hook, or an external read in a conftest as part of a closed assertion.
    helpers = set()
    for stmt in module.body:
        if not isinstance(stmt, (ast.Import, ast.ImportFrom)):
            require(isinstance(stmt, ast.FunctionDef) and not stmt.decorator_list)
            if stmt.name.startswith("pytest_"):
                require(stmt.name in {"pytest_sessionstart", "pytest_sessionfinish"})
            else:
                helpers.add(stmt.name)
    for node in ast.walk(module):
        if isinstance(node, ast.Import):
            require(all(n.name in {"json", "os", "sys", "time"} and not n.asname for n in node.names))
        elif isinstance(node, ast.ImportFrom):
            require(path_import(node))
        elif isinstance(node, ast.Call):
            if isinstance(node.func, ast.Attribute) and node.func.attr == "open":
                require(len(node.args) == 1 and not node.keywords)
                require(isinstance(node.args[0], ast.Constant) and node.args[0].value in ("a", "w"))
            else:
                require(dotted(node.func) in helpers | {"int", "str", "dict", "time.time_ns",
                        "os.getpid", "Path", "json.dumps", "print"})
        elif isinstance(node, ast.Attribute):
            require(node.attr in {"argv", "environ", "getpid", "time_ns", "open", "dumps"})
        elif isinstance(node, ast.Assign):
            require(all(isinstance(t, ast.Name) for t in node.targets))
        elif isinstance(node, (ast.AugAssign, ast.NamedExpr, ast.AnnAssign, ast.Delete, ast.Global,
                               ast.Nonlocal, ast.If, ast.Try, ast.Raise, ast.Assert, ast.Return,
                               ast.For, ast.While, ast.ClassDef, ast.Lambda, ast.IfExp)):
            raise SystemExit(1)


def path_import(stmt):
    return (stmt.module == "pathlib" and not stmt.level and len(stmt.names) == 1
            and stmt.names[0].name == "Path" and not stmt.names[0].asname)


found = False
for name, source in json.load(sys.stdin).items():
    base = pathlib.PurePosixPath(name).name
    require(not any("coding" in line and "#" in line for line in source.splitlines()[:2]))
    tree = ast.parse(source)
    if base == "conftest.py":
        check_observers(tree)
        continue
    require(base.startswith("test_") or base.endswith("_test.py"))
    for stmt in tree.body:
        if isinstance(stmt, ast.ImportFrom):
            require(path_import(stmt))
        else:
            check_test(stmt)
            found = True
require(found)
