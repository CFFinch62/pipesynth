# PipeSynth for VS Code

Highlights PipeSynth programs (`.ps` files) and marks their errors as you type, using `pipesynth check`.

## Install

The extension is not on the Marketplace. Pack it and install the file:

```sh
cd editors/vscode
npx @vscode/vsce package            # writes pipesynth-0.1.0.vsix
code --install-extension pipesynth-0.1.0.vsix
```

To try it without installing, start an editor that loads it from this folder:

```sh
code --extensionDevelopmentPath="$PWD/editors/vscode" examples
```

Checking needs the `pipesynth` command, version 0.6 or later. Put it on `PATH`, or set **PipeSynth: Path** in your user settings.

## Settings

| Setting | Meaning |
| --- | --- |
| `pipesynth.path` | The `pipesynth` command: its name if it is on `PATH`, or its full path. Only your own settings can set it, not a folder's. |
| `pipesynth.tools` | Folder of custom tools, as given to `-tools`. A relative path starts at the workspace folder. |
| `pipesynth.check` | `onType` (the default), `onSave` or `off`. |

The command **PipeSynth: Check This Program** checks the open program at once.

## Notes

- VS Code has no built-in language for `.ps`, but another extension may claim it for PostScript. To choose, click the language name in the status bar, or set `"files.associations": {"*.ps": "pipesynth"}`.
- In a folder you have not trusted, programs are highlighted but not checked, because checking runs a command.
- The check reads the program from the editor, so it sees changes you have not saved. It never runs the program and writes nothing.

## Tests

```sh
go test ./editors/vscode            # builds pipesynth and runs the Node tests with it
```
