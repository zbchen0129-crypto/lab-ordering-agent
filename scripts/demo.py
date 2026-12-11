#!/usr/bin/env python3
"""Demonstrate the review-to-LIS workflow using one synthetic panel."""

import json
import uuid

from verify_workflow import BASE, LIS, call, decision, ordered, submit, text


def main():
    panel = submit(text("", "CBC, BMP"))
    assert panel["state"] == "review" and not panel.get("orderId")
    print("1. Submitted panel with a missing patient ID.")
    print(json.dumps(panel, indent=2))
    status, page = call(BASE, "/review")
    assert status == 200 and panel["panelId"] in page
    revised = panel["extraction"]
    revised["patient_id"] = "synthetic-demo-" + uuid.uuid4().hex[:10]
    assert decision(panel["panelId"], "modify", revised)[0] == 200
    _, ready = call(BASE, "/v1/panels/" + panel["panelId"])
    order_id = ordered(ready)
    status, receipt = call(LIS, "/v1/orders/" + order_id)
    assert status == 200 and receipt["id"] == order_id
    print("2. Reviewer supplied a synthetic patient ID and approved.")
    print(json.dumps(receipt, indent=2))
    status, chain = call(BASE, "/v1/orders/" + order_id + "/audit")
    assert status == 200
    print("3. Order audit chain:")
    for event in chain["events"]:
        print(event["occurredAt"], event["actor"], event["kind"])


if __name__ == "__main__":
    main()
