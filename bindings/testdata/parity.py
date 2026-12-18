"""Runs the cases on standard input through libpipesynth.so and pipesynthd, and
prints the results as JSON. Used by hosts_test.go."""

import base64
import json
import sys

import pipesynth


def outcome(run):
    try:
        return {"output": base64.b64encode(run()).decode()}
    except pipesynth.PipelineError as e:
        return {"status": e.exit_code, "error": str(e)}


cases = json.load(sys.stdin)
results = []
with pipesynth.Client(sys.argv[1]) as client:
    for case in cases:
        data = base64.b64decode(case["input"])
        result = {"socket": outcome(lambda: client.run(case["id"], data))}
        if case["path"]:
            result["library"] = outcome(lambda: pipesynth.run(case["path"], data))
        results.append(result)
json.dump(results, sys.stdout)
