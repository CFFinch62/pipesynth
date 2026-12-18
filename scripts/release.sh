#!/bin/sh
# Build the release archives for one version into dist/:
#     scripts/release.sh v0.1.0
# Each archive holds pipesynth, pipesynthd, the examples, the VS Code extension,
# the README and the license.
set -eu

version=${1:?usage: scripts/release.sh VERSION}
cd "$(dirname "$0")/.."
rm -rf dist
mkdir dist

for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64; do
    os=${target%/*}
    arch=${target#*/}
    name=pipesynth-$version-$os-$arch
    mkdir "dist/$name"
    for cmd in pipesynth pipesynthd; do
        CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath \
            -ldflags "-s -w -X main.version=$version" \
            -o "dist/$name/$cmd" "./cmd/$cmd"
    done
    cp README.md LICENSE "dist/$name/"
    mkdir "dist/$name/examples"
    cp -R examples/README.md examples/*.ps examples/*.json examples/data examples/expected "dist/$name/examples/"
    mkdir -p "dist/$name/editors/vscode/syntaxes"
    cp editors/vscode/README.md editors/vscode/LICENSE editors/vscode/package.json editors/vscode/language-configuration.json \
        editors/vscode/extension.js editors/vscode/check.js editors/vscode/.vscodeignore "dist/$name/editors/vscode/"
    cp editors/vscode/syntaxes/pipesynth.tmLanguage.json "dist/$name/editors/vscode/syntaxes/"
    tar -C dist -czf "dist/$name.tar.gz" "$name"
    rm -r "dist/$name"
done

cd dist
if command -v sha256sum >/dev/null; then
    sha256sum pipesynth-*.tar.gz >checksums.txt
else
    shasum -a 256 pipesynth-*.tar.gz >checksums.txt
fi
