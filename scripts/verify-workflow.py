#!/usr/bin/env python3
"""Verify the synthetic workflow through the normal REST and review endpoints."""

import json
import os
import time
import uuid
from concurrent.futures import ThreadPoolExecutor
from urllib.error import HTTPError
from urllib.parse import urlencode
from urllib.request import Request, urlopen

BASE = os.getenv("LAB_URL", "http://127.0.0.1:3000")
LIS = os.getenv("MOCK_LIS_URL", "http://127.0.0.1:3001")


def call(base, route, data=None, form=False):
    headers = {}
    if data is not None:
        headers["Content-Type"] = (
            "application/x-www-form-urlencoded" if form else "application/json"
        )
        data = urlencode(data).encode() if form else json.dumps(data).encode()
    try:
        with urlopen(Request(base + route, data, headers), timeout=10) as response:
            body = response.read().decode()
            return response.status, (
                json.loads(body) if response.headers.get_content_type() == "application/json"
                else body
            )
    except HTTPError as err:
        return err.code, err.read().decode()


def submit(text):
    status, response = call(BASE, "/v1/panels", {"text": text})
    assert status == 200, response
    return response


def ordered(panel):
    deadline = time.monotonic() + 5
    while panel["state"] == "pending_lis" or not panel.get("orderId"):
        assert time.monotonic() < deadline, panel
        time.sleep(0.1)
        status, panel = call(BASE, "/v1/panels/" + panel["panelId"])
        assert status == 200, panel
    assert panel["state"] == "ordered", panel
    return panel["orderId"]


def audit(order_id, review=None):
    status, receipt = call(LIS, "/v1/orders/" + order_id)
    assert status == 200 and receipt["id"] == order_id, receipt
    status, chain = call(BASE, "/v1/orders/" + order_id + "/audit")
    assert status == 200, chain
    events = chain["events"]
    names = [item["kind"] for item in events]
    assert names[:3] == ["panel_received", "panel_extracted", "rules_evaluated"], names
    assert names.count("lis_order_written") == 1, names
    assert events[-1]["details"]["id"] == order_id, events[-1]
    assert all(event["occurredAt"] for event in events)
    if review:
        assert [event["actor"] for event in events if event["kind"] == "review_completed"] == [
            review
        ], events
    else:
        assert [event["actor"] for event in events if event["kind"] == "lis_order_queued"] == [
            "system:auto"
        ], events


def decision(panel_id, action, extraction=None):
    form = {"action": action, "reviewer": "fixture-reviewer", "note": "Checked synthetic panel"}
    if extraction is not None:
        form["extraction"] = json.dumps(extraction)
    return call(BASE, "/review/" + panel_id, form, form=True)


def text(patient, tests="CBC", additional=""):
    return f"Patient: {patient}\nDraw date: 2025-04-17\nAge: 42\nSex: female\nTests: {tests}\n{additional}"


def main():
    run = "verify-" + uuid.uuid4().hex[:10]
    auto = submit(text(run + "-auto", "CBC, BMP"))
    audit(ordered(auto))
    ambiguous = submit(text("", "CBC"))
    assert ambiguous["state"] == "review" and not ambiguous.get("orderId"), ambiguous
    panel_id = ambiguous["panelId"]
    status, page = call(BASE, "/review")
    assert status == 200 and panel_id in page
    assert decision(panel_id, "approve")[0] == 409
    fixed = ambiguous["extraction"]
    fixed["patient_id"] = run + "-modified"
    assert decision(panel_id, "modify", fixed)[0] == 200
    _, edited = call(BASE, "/v1/panels/" + panel_id)
    audit(ordered(edited), "fixture-reviewer")
    assert decision(panel_id, "reject")[0] == 409

    confirmation = submit(text(run + "-approve", additional="Age: 43"))
    assert confirmation["state"] == "review"
    assert decision(confirmation["panelId"], "approve")[0] == 200
    _, confirmed = call(BASE, "/v1/panels/" + confirmation["panelId"])
    audit(ordered(confirmed), "fixture-reviewer")

    rejected = submit(text("", "BMP"))
    assert decision(rejected["panelId"], "reject")[0] == 200
    _, review_result = call(BASE, "/v1/panels/" + rejected["panelId"])
    assert review_result["state"] == "rejected" and not review_result.get("orderId")

    bad = submit(text(run + "-conflict", "CBC, CBC_DIFF"))
    assert bad["state"] == "rejected" and not bad.get("orderId"), bad

    with ThreadPoolExecutor(max_workers=12) as pool:
        concurrent = list(pool.map(lambda _: submit(text(run + "-racing")), range(12)))
    accepted = [panel for panel in concurrent if panel.get("orderId")]
    blocked = [panel for panel in concurrent if panel["state"] == "rejected"]
    assert len(accepted) == 1 and len(blocked) == 11, concurrent
    audit(ordered(accepted[0]))
    print("Verified auto-order, review (approve/reject/modify), decision recheck, conflict,"
          " review protection, 12-way duplicate race, and complete LIS audit chains.")


if __name__ == "__main__":
    main()
