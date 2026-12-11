#!/usr/bin/env python3
"""Measure the final held-out set against a running OpenAI-backed Lab Agent."""

import argparse
import json
from collections import Counter, defaultdict
from pathlib import Path

from benchmark import percentile
from verify_workflow import call


def evaluate(cases, address):
    counts = defaultdict(Counter)
    exact = ambiguous = reviewed = failed = 0
    durations = []
    for case in cases:
        code, result = call(address, "/v1/panels", {"text": case["input"]})
        true = Counter(case["items"])
        predicted = Counter()
        if code == 200 and result.get("extractor", "").startswith("gpt-4.1-mini"):
            extraction = result["extraction"]
            predicted.update(extraction["items"])
            failed += "extraction could not be verified" in extraction["issues"]
            durations.append(result["llmMs"])
            exact += true == predicted
        else:
            failed += 1
        if case["ambiguous"]:
            ambiguous += 1
            reviewed += code == 200 and result["state"] == "review" and not result.get("orderId")
        for item in ("CBC", "CBC_DIFF", "BMP", "LIPID", "HBA1C", "TSH", "TSH_REFLEX", "UA"):
            counts[item]["tp"] += min(true[item], predicted[item])
            counts[item]["fp"] += max(0, predicted[item] - true[item])
            counts[item]["fn"] += max(0, true[item] - predicted[item])
            counts[item]["tn_absent_panels"] += not true[item] and not predicted[item]
    tp, fp, fn = (sum(row[kind] for row in counts.values()) for kind in ("tp", "fp", "fn"))
    return {
        "panels": len(cases),
        "extraction_failures": failed,
        "exact_panel_accuracy": exact / len(cases),
        "item_precision": tp / (tp + fp) if tp + fp else 0,
        "item_recall": tp / (tp + fn) if tp + fn else 0,
        "item_confusion_by_code": counts,
        "ambiguous_panels": ambiguous,
        "ambiguous_sent_to_review": reviewed,
        "llm_p50_ms": percentile(durations, 0.50),
        "llm_p95_ms": percentile(durations, 0.95),
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("held_out", type=Path)
    parser.add_argument("--base", default="http://127.0.0.1:3000")
    parser.add_argument("--final-acceptance", action="store_true")
    args = parser.parse_args()
    if not args.final_acceptance:
        parser.error("--final-acceptance is required")
    code, health = call(args.base, "/v1/health")
    if code != 200 or health.get("extractor") != "openai":
        parser.error("the Agent must use its configured OpenAI extractor")
    cases = [json.loads(line) for line in args.held_out.read_text().splitlines() if line.strip()]
    if len(cases) != 50 or any(not case["id"].startswith("held-out-") for case in cases):
        parser.error("expected the 50-panel held-out split")
    report = evaluate(cases, args.base)
    print(json.dumps(report, indent=2))
    if (
        report["exact_panel_accuracy"] < 0.95
        or report["ambiguous_sent_to_review"] != report["ambiguous_panels"]
        or report["extraction_failures"]
    ):
        raise SystemExit(1)


if __name__ == "__main__":
    main()
