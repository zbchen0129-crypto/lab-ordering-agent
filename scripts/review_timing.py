#!/usr/bin/env python3
"""Run a paired, human-timed comparison with the real Lab Agent review page."""

import argparse
import hashlib
import http.client
import json
import time
from dataclasses import dataclass
from html import escape
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path
from urllib.parse import parse_qs, urlsplit

BATCH = Path(__file__).parent / "fixtures" / "review-timing.json"
PHASES = (("manual", "A"), ("queue", "B"), ("queue", "A"), ("manual", "B"))
LABEL = {"manual": "手工核对", "queue": "审核队列"}
RULES = """
<details open><summary>统一判定规则</summary><ul>
<li>患者标识、有效采集日期和检验项目必填。各面板没有历史订单。同单重复或
CBC 与 CBC_DIFF、TSH 与 TSH_REFLEX 同时出现时驳回。</li>
<li>LIPID 需要确认空腹。TSH 需要年龄，成人还需要性别。TSH_REFLEX 只接受年龄 18–130 且有性别的面板。</li>
<li>只用原文的 Verified supplement 补齐所需信息。现有数据足以通过时选 Approve。
必须填改已核实信息时选 Modify。缺少凭据或禁止组合无法解决时选 Reject。
无关字段的冲突在复核后可确认通过。</li>
<li>两种方式都留下简短理由。修改只填写已核实字段，例如
<code>fasting=yes</code>。审核队列中直接修改提取 JSON 的对应值。</li></ul></details>
"""
STYLE = """
:root{color:#173230;background:#f0f5f2;font:16px/1.55 system-ui,sans-serif}
body{max-width:60rem;margin:auto;padding:1.2rem 1rem 4rem}
h1,h2{line-height:1.25} .muted{color:#3e5b56}
article,details,.result{background:white;border:1px solid #abc2b9;border-radius:.5rem;
padding:1rem;margin:1rem 0}
pre,code{font-family:ui-monospace,monospace} pre{white-space:pre-wrap}
label{display:block;margin:.5rem 0} input,select,button{font:inherit;color:inherit}
input,select{padding:.35rem;border:1px solid #788e87;border-radius:.25rem}
button,.button{display:inline-block;border:0;background:#185e51;color:white;cursor:pointer;
border-radius:.4rem;padding:.55rem .9rem;font-weight:600;text-decoration:none}
iframe{width:100%;height:70vh;border:1px solid #abc2b9;border-radius:.5rem;background:white}
.notice{border-left:.3rem solid #a44423;padding:.55rem 1rem;background:#fff4df;margin:1rem 0}
.clock{position:sticky;top:0;background:#f0f5f2;padding:.65rem 0;z-index:1}
table{border-collapse:collapse} th,td{text-align:left;padding:.45rem .75rem;border-bottom:1px solid #abc2b9}
"""


class StudyError(Exception):
    pass


@dataclass
class Case:
    id: str
    original: str
    expected: dict


class Study:
    def __init__(self, agent, output):
        self.agent = urlsplit(agent)
        self.output = output
        raw = BATCH.read_bytes()
        self.digest = hashlib.sha256(raw).hexdigest()
        self.cases = [
            Case(row["id"], row["input"], row["expected"]) for row in json.loads(raw)
        ]
        self.state = (
            json.loads(output.read_text())
            if output.exists()
            else {"batch_sha256": self.digest, "phases": [], "active": None}
        )
        if self.state["batch_sha256"] != self.digest:
            raise StudyError("结果文件使用了另一批面板。请选择新的结果路径。")

    def save(self):
        self.output.parent.mkdir(parents=True, exist_ok=True)
        temp = self.output.with_suffix(".tmp")
        temp.write_text(json.dumps(self.state, ensure_ascii=False, indent=2) + "\n")
        temp.replace(self.output)

    def agent_request(self, method, path, data=None):
        connection = http.client.HTTPConnection(self.agent.netloc, timeout=8)
        try:
            headers = {}
            if data is not None:
                headers["Content-Type"] = (
                    "application/x-www-form-urlencoded"
                    if path.startswith("/review/")
                    else "application/json"
                )
            connection.request(method, path, body=data, headers=headers)
            response = connection.getresponse()
            return response.status, response.read()
        finally:
            connection.close()

    def group(self, group):
        return [case for case in self.cases if case.id.startswith(group)]

    def start(self):
        if self.state["active"] is not None or len(self.state["phases"]) == len(PHASES):
            return
        mode, group = PHASES[len(self.state["phases"])]
        queue = {}
        if mode == "queue":
            status, health = self.agent_request("GET", "/v1/health")
            if (
                status != 200
                or json.loads(health).get("extractor") != "synthetic-fixture"
            ):
                raise StudyError(
                    "请使用独立的 Lab Agent，并设置 LAB_EXTRACTOR=fixture。"
                )
            status, page = self.agent_request("GET", "/review")
            if status != 200 or b"No pending orders." not in page:
                raise StudyError("请使用空的审核队列启动试验。")
            for case in self.group(group):
                status, raw = self.agent_request(
                    "POST", "/v1/panels", json.dumps({"text": case.original}).encode()
                )
                if status != 200:
                    raise StudyError(f"{case.id} 入队失败（HTTP {status}）。")
                response = json.loads(raw)
                if response["state"] != "review":
                    raise StudyError(f"{case.id} 没有进入人工审核。")
                queue[response["panelId"]] = {
                    "case": case.id,
                    "original": response["extraction"],
                }
        self.state["active"] = {
            "mode": mode,
            "group": group,
            "queue": queue,
            "submissions": {},
            "start_monotonic": time.monotonic(),
        }
        self.save()

    def active_queue(self):
        active = self.state["active"]
        if active is None or active["mode"] != "queue":
            raise StudyError("审核队列阶段尚未开始。")
        return active

    def submit_review(self, path, data, fields):
        active = self.active_queue()
        panel_id = path.removeprefix("/review/")
        if panel_id not in active["queue"]:
            raise StudyError("该面板不属于当前计时批次。")
        status, body = self.agent_request("POST", path, data)
        if status != 303:
            return status, body
        item = active["queue"][panel_id]
        action = fields.get("action", "")
        changes = {}
        if action == "modify":
            edited = json.loads(fields["extraction"])
            changes = {
                key: value
                for key, value in edited.items()
                if key != "issues" and value != item["original"].get(key)
            }
        active["submissions"][item["case"]] = {
            "action": action,
            "changes": changes,
            "reason": fields.get("note", ""),
        }
        self.save()
        return status, body

    def manual_results(self, group, fields):
        results = {}
        for case in self.group(group):
            action = fields.get(f"action-{case.id}", "")
            reason = fields.get(f"note-{case.id}", "").strip()
            if action not in ("approve", "modify", "reject") or not reason:
                raise StudyError(f"{case.id} 需要选择结论并填写理由。")
            changes = {}
            if action == "modify":
                name, equals, value = fields.get(f"change-{case.id}", "").partition("=")
                if not equals or not name.strip() or not value.strip():
                    raise StudyError(f"{case.id} 的修改请写成 字段=新值。")
                name, value = name.strip(), value.strip()
                if name == "age_years":
                    try:
                        value = int(value)
                    except ValueError as exc:
                        raise StudyError(f"{case.id} 的 age_years 请填整数。") from exc
                changes[name] = value
            results[case.id] = {"action": action, "changes": changes, "reason": reason}
        return results

    def finish(self, fields):
        ended = time.monotonic()
        active = self.state["active"]
        if active is None:
            return
        mode, group = active["mode"], active["group"]
        cases = self.group(group)
        if mode == "queue":
            submissions = active["submissions"]
            if len(submissions) != len(cases):
                raise StudyError(f"本组还有 {len(cases) - len(submissions)} 单待提交。")
        else:
            submissions = self.manual_results(group, fields)
        elapsed = ended - active["start_monotonic"]
        if elapsed <= 0:
            raise StudyError(
                "计时过程中 Cloud 宿主机已重启。请在独立队列上新开一次试验。"
            )
        outcomes = {}
        for case in cases:
            actual = submissions[case.id]
            correct = all(actual[key] == value for key, value in case.expected.items())
            outcomes[case.id] = dict(actual, matches_expected=correct)
        self.state["phases"].append(
            {
                "mode": mode,
                "group": group,
                "elapsed_seconds": elapsed,
                "cases": outcomes,
                "correct": sum(
                    value["matches_expected"] for value in outcomes.values()
                ),
            }
        )
        self.state["active"] = None
        if len(self.state["phases"]) == len(PHASES):
            totals = {
                mode: {
                    "cases": sum(
                        len(item["cases"])
                        for item in self.state["phases"]
                        if item["mode"] == mode
                    ),
                    "correct": sum(
                        item["correct"]
                        for item in self.state["phases"]
                        if item["mode"] == mode
                    ),
                    "seconds": sum(
                        item["elapsed_seconds"]
                        for item in self.state["phases"]
                        if item["mode"] == mode
                    ),
                }
                for mode in LABEL
            }
            self.state["totals"] = totals
            self.state["queue_time_reduction_percent"] = 100 * (
                1 - totals["queue"]["seconds"] / totals["manual"]["seconds"]
            )
        self.save()

    def page(self, notice="", fields=None):
        active = self.state["active"]
        finished = len(self.state["phases"])
        if "totals" in self.state:
            totals = self.state["totals"]
            rows = "".join(
                f"<tr><th>{LABEL[mode]}</th><td>{row['seconds']:.2f} 秒</td>"
                f"<td>{row['correct']}/{row['cases']}</td></tr>"
                for mode, row in totals.items()
            )
            body = (
                "<h2>计时已完成</h2><table><thead><tr><th>方式</th><th>总用时</th>"
                "<th>判定与修改正确</th></tr></thead><tbody>"
                + rows
                + "</tbody></table>"
                '<p><a class="button" href="/result.json" download="review-timing.json">下载计时结果</a></p>'
            )
        elif active is None:
            mode, group = PHASES[finished]
            body = (
                f"<h2>第 {finished + 1} / {len(PHASES)} 阶段 · {LABEL[mode]} {group} 组</h2>"
                "<p>每阶段 10 单。A 组先手工，B 组先队列。准备好连续完成这组后再开始。</p>"
                + RULES
                + '<form method="post" action="/start"><button>开始计时</button></form>'
            )
        else:
            mode, group = active["mode"], active["group"]
            elapsed = max(0, int(time.monotonic() - active["start_monotonic"]))
            clock = (
                f'<div class="clock"><strong>{LABEL[mode]} {group} 组</strong> · '
                f'<span id="clock">{elapsed}</span> 秒</div>'
                f'<script>let t={elapsed};setInterval(()=>document.getElementById("clock").textContent=++t,1000);</script>'
            )
            if mode == "queue":
                body = (
                    clock
                    + "<p>在下方审核页点开 <strong>Original request</strong>，用原文和规则核对。"
                    "Reviewer 统一填 <code>timing-reviewer</code>，每单留简短理由。"
                    "审核页显示 <strong>No pending orders.</strong> 后结束本组。</p>"
                    + RULES
                    + '<iframe title="Lab Agent 审核页" src="/review"></iframe>'
                    '<form method="post" action="/finish"><button>结束本组</button></form>'
                )
            else:
                fields = fields or {}
                cards = ""
                for case in self.group(group):
                    chosen = fields.get(f"action-{case.id}", "")
                    options = "".join(
                        f'<option value="{key}"{" selected" if chosen == key else ""}>{label}</option>'
                        for key, label in (
                            ("", "请选择"),
                            ("approve", "通过"),
                            ("modify", "修改后通过"),
                            ("reject", "驳回"),
                        )
                    )
                    note = escape(fields.get(f"note-{case.id}", ""), quote=True)
                    change = escape(fields.get(f"change-{case.id}", ""), quote=True)
                    cards += (
                        f"<article><h3>{case.id}</h3><pre>{escape(case.original)}</pre>"
                        f'<label>结论 <select name="action-{case.id}" required>{options}</select></label>'
                        f'<label>理由 <input name="note-{case.id}" value="{note}" maxlength="1000" required></label>'
                        f'<label>修改字段 <input name="change-{case.id}" value="{change}" maxlength="128" '
                        'placeholder="仅修改后通过时填写 字段=新值"></label></article>'
                    )
                body = (
                    clock
                    + RULES
                    + '<form method="post" action="/finish">'
                    + cards
                    + ("<button>提交 10 单并结束本组</button></form>")
                )
        message = (
            f'<p class="notice" role="alert">{escape(notice)}</p>' if notice else ""
        )
        return (
            '<!doctype html><html lang="zh-CN"><meta charset="utf-8">'
            '<meta name="viewport" content="width=device-width, initial-scale=1">'
            f"<title>Lab 人工审核计时</title><style>{STYLE}</style>"
            f"<body><h1>Lab 人工审核计时</h1>{message}{body}</body></html>"
        ).encode()


def serve(study, host, port, public_origin):
    class Handler(BaseHTTPRequestHandler):
        def send(self, status, body=b"", content_type="text/html; charset=utf-8"):
            self.send_response(status)
            self.send_header("Content-Type", content_type)
            self.send_header("Content-Length", str(len(body)))
            self.send_header("Cache-Control", "no-store")
            self.end_headers()
            self.wfile.write(body)

        def redirect(self, path):
            self.send_response(303)
            self.send_header("Location", path)
            self.send_header("Content-Length", "0")
            self.end_headers()

        def do_GET(self):
            try:
                if self.path == "/":
                    self.send(200, study.page())
                elif self.path == "/result.json" and "totals" in study.state:
                    self.send(
                        200,
                        study.output.read_bytes(),
                        "application/json; charset=utf-8",
                    )
                elif self.path == "/review":
                    study.active_queue()
                    status, response = study.agent_request("GET", "/review")
                    self.send(status, response)
                else:
                    self.send(404, b"Not found")
            except (StudyError, OSError) as exc:
                self.send(409, study.page(str(exc)))

        def do_POST(self):
            fields = {}
            try:
                origin = self.headers.get("Origin")
                if (
                    origin
                    and origin != public_origin
                    and urlsplit(origin).netloc != self.headers.get("Host")
                ):
                    self.send(403, b"Invalid origin")
                    return
                length = int(self.headers.get("Content-Length", "0"))
                if not 0 <= length <= 64 * 1024:
                    self.send(413, b"Form is too large")
                    return
                body = self.rfile.read(length)
                fields = {key: vals[0] for key, vals in parse_qs(body.decode()).items()}
                if self.path == "/start":
                    study.start()
                    self.redirect("/")
                elif self.path == "/finish":
                    study.finish(fields)
                    self.redirect("/")
                elif self.path.startswith("/review/"):
                    status, reply = study.submit_review(self.path, body, fields)
                    if status == 303:
                        self.redirect("/review")
                    else:
                        message = escape(reply.decode(errors="replace").strip())
                        self.send(
                            status,
                            f'<p>{message}</p><p><a href="/review">返回审核列表</a></p>'.encode(),
                        )
                else:
                    self.send(404, b"Not found")
            except (StudyError, OSError, ValueError) as exc:
                self.send(400, study.page(str(exc), fields))

    with HTTPServer((host, port), Handler) as server:
        print(f"Review timing ready on {host}:{port}", flush=True)
        server.serve_forever()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--agent", default="http://127.0.0.1:3000")
    parser.add_argument("--host", default="127.0.0.1")
    parser.add_argument("--port", type=int, default=3004)
    parser.add_argument("--public-origin", default="")
    parser.add_argument("--output", type=Path, default=Path("runs/review-timing.json"))
    args = parser.parse_args()
    if urlsplit(args.agent).scheme != "http" or not urlsplit(args.agent).netloc:
        parser.error("--agent requires the local HTTP address of the Lab Agent")
    serve(
        Study(args.agent, args.output),
        args.host,
        args.port,
        args.public_origin.rstrip("/"),
    )


if __name__ == "__main__":
    main()
