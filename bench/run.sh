#!/usr/bin/env bash
# Compares every program here, and the examples that read files, with their
# unoptimized form. Usage: bench/run.sh [MILLIONS OF ROWS]   (default 4, over 100 MB)
set -euo pipefail
export LC_ALL=C
cd "$(dirname "$0")/.."
repo=$PWD rows=$(( ${1:-4} * 1000000 ))
dir=$(mktemp -d)
trap 'rm -rf -- "$dir"' EXIT
go build -o "$dir/pipesynth" ./cmd/pipesynth

cd "$dir"
awk -v n="$rows" 'BEGIN {
  srand(1); split("ok ok ok ok ok ok ok timeout refused retry", w, " ")
  for (i = 0; i < n; i++) printf "%d\t%.2f\t%s\tsession-%d\n", rand() * 200000, rand() * 1000, w[int(rand() * 10) + 1], i > "tx.tsv"
  for (i = 0; i < 200000; i++) printf "%d\tuser %d\n", i, i % 150000 > "users.tsv"
  for (i = 0; i < n; i++) printf "2026-12-17 app[%d]: %s something happened\n", i % 999, rand() < 0.2 ? "ERR_" int(rand() * 5000) : "fine" > "today.log"
  for (i = 0; i < 4900; i++) print "ERR_" i > "baseline.log"
}'
ls -lh tx.tsv today.log | awk '{ print $NF ": " $5 }'
for program in "$repo"/bench/*.ps "$repo"/examples/{novel_errors,user_spending}.ps; do
  printf '\n== %s\n' "$(basename "$program" .ps)"
  ./pipesynth bench "$program"
done
