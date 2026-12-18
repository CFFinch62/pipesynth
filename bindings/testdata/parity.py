"""Runs the cases on standard input through libpipesynth.so and pipesynthd, and
prints the results as JSON. Used by hosts_test.go."""

import base64
import json
import os
import sys
import tempfile

import pipesynth


def outcome(run):
    try:
        return {"output": base64.b64encode(run()).decode()}
    except pipesynth.PipelineError as e:
        return {"status": e.exit_code, "error": str(e)}


def by_file(path, data, args):
    with tempfile.TemporaryDirectory() as tmp:
        source, target = os.path.join(tmp, "in"), os.path.join(tmp, "out")
        with open(source, "wb") as f:
            f.write(data)
        pipesynth.run_file(path, source, target, args)
        with open(target, "rb") as f:
            return f.read()


cases = json.load(sys.stdin)
results = []
with pipesynth.Client(sys.argv[1]) as client:
    for case in cases:
        data = base64.b64decode(case["input"])
        args = case["args"] or []
        result = {"socket": outcome(lambda: client.run(case["id"], data, args))}
        if case["path"]:
            result["library"] = outcome(lambda: pipesynth.run(case["path"], data, args))
        if case["path"] and args:
            result["library, with files"] = outcome(lambda: by_file(case["path"], data, args))
        results.append(result)
json.dump(results, sys.stdout)
