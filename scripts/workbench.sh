#!/usr/bin/env bash
# Start the PipeSynth workbench and open it in the browser.
#
#   scripts/workbench.sh [program.ps] [workbench options]
#
# Run it from the folder that holds your data. It rebuilds pipesynth first
# when any Go source or workbench page is newer than the binary. A symlink to
# it works too, for example: ln -s "$PWD/scripts/workbench.sh" ~/.local/bin/psw
set -euo pipefail

repo=$(cd "$(dirname "$(readlink -f "${BASH_SOURCE[0]}")")/.." && pwd)
bin="$repo/pipesynth"

if [[ ! -x $bin ]] || [[ -n $(find "$repo/cmd" "$repo/internal" "$repo/go.mod" -newer "$bin" -type f -print -quit) ]]; then
	echo "Building pipesynth..." >&2
	(cd "$repo" && go build -o pipesynth ./cmd/pipesynth)
fi

exec "$bin" workbench -open "$@"
