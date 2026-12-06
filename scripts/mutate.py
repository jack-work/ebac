#!/usr/bin/env python3
"""mutate.py: run declared mutants against the tests that claim to catch them (testing standard section 4).

Each mutant is one line of a TSV file (# comments, blank lines ignored):
    id <TAB> file <TAB> old <TAB> new <TAB> package <TAB> test-regex
old must occur EXACTLY ONCE in file; new replaces it ("\\n" and "\\t" are escapes). A row carries no line
number: an edit elsewhere in the file must not invalidate it.

    mutate.py MUTANTS.tsv         run each mutant against its tests
    mutate.py --check FILE...     static: no go, no git, no test run (what the flake check runs)

Outcomes of a run, one per mutant (and the tool's own failure):
    killed           the named tests FAILED with the mutant applied
    not-caught       the named tests PASSED with the mutant applied (the claim is false)
    didnt-apply      old does not occur exactly once in file
    didnt-compile    the package does not build with the mutant (no evidence either way)
Exit: 0 every mutant killed; 1 any other outcome; 2 a tool failure (bad input, go missing, tree not restored).
The tree is restored byte for byte after every mutant (checked); one instance runs at a time (flock).

--check fails a row when its file is missing, old does not occur exactly once, or no Test function in the package directory matches the first path element of its test regex (a subtest after "/" is
not looked up). It cannot say a mutant is still killed; a run does.
"""
import fcntl, glob, os, re, subprocess, sys

def esc(s):
    return s.replace("\\n", "\n").replace("\\t", "\t")

def modroot(pkg):
    """The Go module directory holding pkg (a nested go.mod, e.g. ./sdk), and pkg relative to it."""
    parts = pkg.lstrip("./").split("/")
    for i in range(len(parts), 0, -1):
        d = "/".join(parts[:i])
        if os.path.exists(os.path.join(d, "go.mod")):
            rest = "/".join(parts[i:])
            return d, "./" + rest if rest else "."
    return ".", pkg

def rows_of(path):
    rows = []
    for n, line in enumerate(open(path), 1):
        if not line.strip() or line.startswith("#"):
            continue
        f = line.rstrip("\n").split("\t")
        if len(f) != 6:
            raise ValueError(f"{path}:{n}: want 6 tab-separated fields, got {len(f)}")
        rows.append(f)
    return rows

def check(paths):
    root = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
    os.chdir(root)
    names = {}
    bad = 0
    total = 0
    for path in paths:
        try:
            rows = rows_of(path)
        except ValueError as e:
            print(e, file=sys.stderr); return 2
        for mid, f, old, new, pkg, rx in rows:
            total += 1
            why = ""
            try:
                cnt = open(f).read().count(esc(old))
            except FileNotFoundError:
                cnt = -1
            d = pkg.strip("/").lstrip("./") or "."
            if d not in names:
                names[d] = [m for t in glob.glob(d + "/*_test.go") for m in re.findall(r"^func (Test\w+)\(", open(t).read(), re.M)]
            first = rx.split("/")[0]
            try:
                hit = any(re.search(first, t) for t in names[d])
            except re.error:
                hit = False
            if cnt == -1:
                why = f"no file {f}"
            elif cnt != 1:
                why = f"old occurs {cnt} times in {f}"
            elif not hit:
                why = f"no test in {d} matches {first}"
            if why:
                bad += 1
                print(f"{path}\t{mid}\t{why}")
    print(f"# {total} rows, {bad} failing")
    return 1 if bad else 0

def main():
    if len(sys.argv) > 1 and sys.argv[1] == "--check":
        return check(sys.argv[2:])
    if len(sys.argv) != 2:
        print("usage: mutate.py MUTANTS.tsv", file=sys.stderr); return 2
    root = subprocess.run(["git", "rev-parse", "--show-toplevel"], capture_output=True, text=True)
    if root.returncode:
        print("not in a git tree", file=sys.stderr); return 2
    os.chdir(root.stdout.strip())
    lock = open("/tmp/ebac-mutate.lock", "w")
    try:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
    except OSError:
        print("another mutate.py is running", file=sys.stderr); return 2
    head = subprocess.run(["git", "rev-parse", "HEAD"], capture_output=True, text=True).stdout.strip()
    rows = []
    for n, line in enumerate(open(sys.argv[1]), 1):
        if not line.strip() or line.startswith("#"):
            continue
        f = line.rstrip("\n").split("\t")
        if len(f) != 6:
            print(f"{sys.argv[1]}:{n}: want 6 tab-separated fields, got {len(f)}", file=sys.stderr); return 2
        rows.append(f)
    print(f"# mutants at {head} (working tree: {'clean' if not subprocess.run(['git','status','--porcelain'],capture_output=True,text=True).stdout else 'DIRTY'})")
    worst = 0
    for mid, path, old, new, pkg, rx in rows:
        old, new = esc(old), esc(new)
        orig = open(path, "rb").read()
        text = orig.decode()
        cnt = text.count(old)
        if cnt != 1:
            print(f"{mid}\tdidnt-apply\t{path}: old occurs {cnt} times"); worst = max(worst, 1); continue
        at = text[: text.index(old)].count("\n") + 1
        try:
            open(path, "w").write(text.replace(old, new, 1))
            cwd, gpkg = modroot(pkg)
            b = subprocess.run(["go", "test", "-count=1", "-run", "^$", gpkg], capture_output=True, text=True, cwd=cwd)
            if b.returncode:
                print(f"{mid}\tdidnt-compile\t{path}:{at}: {b.stdout.strip().splitlines()[-1] if b.stdout.strip() else b.stderr.strip()[:200]}")
                worst = max(worst, 1); continue
            t = subprocess.run(["go", "test", "-count=1", "-run", rx, gpkg], capture_output=True, text=True, cwd=cwd)
            fails = [l.split()[2] for l in t.stdout.splitlines() if l.startswith("--- FAIL")]
            if t.returncode and fails:
                print(f"{mid}\tkilled\t{path}:{at}\tby {','.join(sorted(set(fails)))}")
            elif t.returncode:
                print(f"{mid}\tdidnt-compile\t{path}:{at}: tests did not run: {t.stdout.strip()[-200:]}"); worst = max(worst, 1)
            else:
                print(f"{mid}\tnot-caught\t{path}:{at}\t{rx} passed"); worst = max(worst, 1)
        except FileNotFoundError as e:
            print(f"tool failure: {e}", file=sys.stderr); return 2
        finally:
            open(path, "wb").write(orig)
        if open(path, "rb").read() != orig:
            print(f"tool failure: {path} not restored", file=sys.stderr); return 2
    return worst

if __name__ == "__main__":
    sys.exit(main())
