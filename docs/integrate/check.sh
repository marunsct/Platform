#!/usr/bin/env bash
# SPDX-License-Identifier: Apache-2.0
# Follows the integration files as their reader would: in an empty folder it writes the files of step 3, runs the
# install command and the proof of step 4 as they are written, and wants "20 of 20 checks passed".
#
#   docs/integrate/check.sh [fastapi] [nextjs] [express] [go]     (default: all four)
#
# Needs go; python3 with venv for fastapi; node and npm for nextjs and express. Ports: two free ones instead of 8000 and
# the checker's own. MATURA_CONFORMANCE names a checker that is built already.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
MATURA_SRC="$(cd "$here/../.." && pwd)"
export MATURA_SRC
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/bin"
if [ -n "${MATURA_CONFORMANCE:-}" ]; then
    ln -s "$(realpath "$MATURA_CONFORMANCE")" "$tmp/bin/matura-conformance"
else
    (cd "$MATURA_SRC" && go build -o "$tmp/bin/" ./cmd/matura-conformance)
fi
export PATH="$tmp/bin:$PATH"

# writes the files of a guide to the current folder, and its two scripts to $2: install.sh and prove.sh
extract() {
    python3 -I - "$1" "$2" <<'PY'
import pathlib, re, socket, sys

text = pathlib.Path(sys.argv[1]).read_text()
scripts = pathlib.Path(sys.argv[2])


def free():
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return str(s.getsockname()[1])


port = free()
files = re.findall(r"^\*\*`([^`]+)`\*\*[^\n]*\n```\w+\n(.*?)^```$", text, re.M | re.S)
if not files:
    sys.exit("no files in step 3")
for name, content in files:
    path = pathlib.Path(name)
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(content.replace("8000", port))
shell = re.findall(r"^```sh\n(.*?)^```$", text, re.M | re.S)
install, = [b for b in shell if "$MATURA_SRC/sdk" in b]
prove, = [b for b in shell if "matura-conformance signin" in b]
(scripts / "install.sh").write_text("set -e\n" + install)
(scripts / "prove.sh").write_text(prove.replace("8000", port).replace(
    "matura-conformance signin", f"matura-conformance signin --issuer-addr 127.0.0.1:{free()}"))
PY
}

failed=0
[ $# -gt 0 ] || set -- fastapi nextjs express go
for stack in "$@"; do
    echo "== $stack"
    mkdir -p "$tmp/$stack/app" "$tmp/$stack/scripts"
    cd "$tmp/$stack/app"
    extract "$here/$stack.md" "$tmp/$stack/scripts"
    if [ "$stack" = nextjs ]; then # what every Next.js app has
        echo 'export default ({ children }: { children: React.ReactNode }) => <html><body>{children}</body></html>;' > app/layout.tsx
    fi
    if [ "$stack" = fastapi ]; then
        python3 -m venv "$tmp/venv"
        export PATH="$tmp/venv/bin:$PATH"
    fi
    bash "$tmp/$stack/scripts/install.sh" > "$tmp/$stack/install.log" 2>&1 || { cat "$tmp/$stack/install.log"; failed=1; continue; }
    bash "$tmp/$stack/scripts/prove.sh" || true
    if [ "$(tail -n 1 signin.log)" != "20 of 20 checks passed" ]; then
        echo "$stack: not every check passed. The app said:"
        cat app.log
        failed=1
    fi
    cd "$here"
done
exit $failed
