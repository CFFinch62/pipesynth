#!/usr/bin/env python3
"""
PipeSynth Phase 1 MVP: Registry Loader, DAG Planner, Gap Analyzer & POSIX Script Emitter.
Zero external dependencies (Python 3.9+ stdlib only).
"""

import json
import sys
from dataclasses import dataclass, field
from pathlib import Path
from typing import Any, Dict, List, Optional


@dataclass
class DagNode:
    node_id: str
    algebraic_op: str
    params: Dict[str, Any] = field(default_factory=dict)
    inputs: List[str] = field(default_factory=list)  # Upstream node_ids
    source_expr: Optional[str] = None


@dataclass
class GapSpec:
    gap_id: str
    algebraic_op: str
    params: Dict[str, Any]
    input_delimiter: str
    output_delimiter: str
    c99_scaffold: str


class ToolRegistry:
    def __init__(self, manifest_path: str):
        data = json.loads(Path(manifest_path).read_text(encoding="utf-8"))
        self.by_op: Dict[str, Dict[str, Any]] = {}
        for item in data["manifests"]:
            self.by_op[item["algebraic_op"]] = item

    def lookup(self, algebraic_op: str) -> Optional[Dict[str, Any]]:
        return self.by_op.get(algebraic_op)


def generate_c99_filter_scaffold(op_name: str, params: Dict[str, Any]) -> str:
    return f"""/* Auto-generated PipeSynth Micro-Tool Scaffold: {op_name} */
/* Params: {json.dumps(params)} */
#include <stdio.h>
#include <stdlib.h>
#include <string.h>

#define MAX_LINE 65536

int main(void) {{
    char line[MAX_LINE];
    while (fgets(line, sizeof(line), stdin) != NULL) {{
        size_t len = strlen(line);
        if (len > 0 && line[len - 1] == '\n') {{
            line[len - 1] = '\0';
        }}
        /* TODO: Implement atomic stream transform for {op_name} */
        printf("%s\n", line);
    }}
    if (ferror(stdin)) {{
        fprintf(stderr, "pipesynth:{op_name}: stdin read error\n");
        return 1;
    }}
    return 0;
}}
"""


class PipeSynthCompiler:
    def __init__(self, registry: ToolRegistry, opt_mode: str = "fastest"):
        self.registry = registry
        self.opt_mode = opt_mode

    def compile_dag(self, nodes: List[DagNode], root_id: str) -> Dict[str, Any]:
        node_map = {n.node_id: n for n in nodes}
        gaps: List[GapSpec] = []

        def render_node(nid: str, is_root: bool = False) -> str:
            node = node_map[nid]
            if node.algebraic_op == "SourceFile":
                return f"cat '{node.params['path']}'"

            manifest = self.registry.lookup(node.algebraic_op)
            if not manifest:
                gaps.append(
                    GapSpec(
                        gap_id=f"gap_{node.node_id}",
                        algebraic_op=node.algebraic_op,
                        params=node.params,
                        input_delimiter="tab",
                        output_delimiter="tab",
                        c99_scaffold=generate_c99_filter_scaffold(node.algebraic_op, node.params),
                    )
                )
                return f"./bin/ps_{node.algebraic_op.lower()}"

            cmd = manifest["template"]
            for k, v in node.params.items():
                cmd = cmd.replace(f"{{{{{k}}}}}", str(v))

            input_specs = manifest["io_contract"]["inputs"]
            if len(input_specs) == 1 and input_specs[0]["mode"] == "stdin":
                upstream = render_node(node.inputs[0])
                if upstream.startswith("cat '") and manifest["binary"] in ("grep", "awk", "sed"):
                    file_path = upstream[5:-1]
                    return f"{cmd} '{file_path}'"
                return f"{upstream} | {cmd}"

            if len(input_specs) >= 2:
                for idx, spec in enumerate(input_specs):
                    sub_expr = render_node(node.inputs[idx])
                    cmd = cmd.replace(f"{{{{{spec['name']}}}}}", f"<({sub_expr})")
                return cmd

            return cmd

        pipeline_body = render_node(root_id, is_root=True)
        script = (
            "#!/usr/bin/env bash\n"
            "set -euo pipefail\n"
            "export LC_ALL=C\n\n"
            f"{pipeline_body}\n"
        )
        return {
            "script": script,
            "gaps": [g.__dict__ for g in gaps],
        }


if __name__ == "__main__":
    # Reference Test: Relational diff + frequency count (today.log vs baseline.log)
    reg = ToolRegistry("pipesynth-core-manifests.json")
    compiler = PipeSynthCompiler(reg)

    dag = [
        DagNode("src_today", "SourceFile", {"path": "today.log"}),
        DagNode("ext_today", "ExtractMatches", {"pattern": "ERR_[0-9]+"}, ["src_today"]),
        DagNode("srt_today", "Sort", {"col": 1, "flags": "u"}, ["ext_today"]),
        DagNode("src_base", "SourceFile", {"path": "baseline.log"}),
        DagNode("ext_base", "ExtractMatches", {"pattern": "ERR_[0-9]+"}, ["src_base"]),
        DagNode("srt_base", "Sort", {"col": 1, "flags": "u"}, ["ext_base"]),
        DagNode("novel_set", "SetDifferenceLeft", {}, ["srt_today", "srt_base"]),
        DagNode("filt_today", "FilterBySet", {}, ["src_today", "novel_set"]),
        DagNode("ext_novel", "ExtractMatches", {"pattern": "ERR_[0-9]+"}, ["filt_today"]),
        DagNode("srt_novel", "Sort", {"col": 1, "flags": ""}, ["ext_novel"]),
        DagNode("cnt_novel", "CountAdjacent", {}, ["srt_novel"]),
        DagNode("final_sort", "Sort", {"col": 2, "flags": "nr"}, ["cnt_novel"]),
    ]

    result = compiler.compile_dag(dag, "final_sort")
    print("=== EMITTED SCRIPT ===")
    print(result["script"])
    print(f"=== DETECTED GAPS: {len(result['gaps'])} ===")
