#!/usr/bin/env python3
"""Run a timed, concurrent REST-to-LIS benchmark in synthetic fixture mode."""

import argparse
import http.client
import json
import math
import os
import threading
import time
import uuid
from concurrent.futures import ThreadPoolExecutor
from urllib.parse import urlsplit


def percentile(samples, p):
    return sorted(samples)[math.ceil(p * len(samples)) - 1] if samples else None


def request(connection, method, path, body=None):
    headers = {"Content-Type": "application/json"} if body is not None else {}
    connection.request(method, path, body=body, headers=headers)
    response = connection.getresponse()
    data = response.read()
    if response.status != 200:
        raise RuntimeError(f"HTTP {response.status}")
    return json.loads(data)


def benchmark(address, workers, duration):
    url = urlsplit(address)
    if url.scheme != "http" or not url.netloc:
        raise ValueError("use an HTTP endpoint running the synthetic demo")

    def connect():
        return http.client.HTTPConnection(url.netloc, timeout=10)

    with_connection = connect()
    try:
        health = request(with_connection, "GET", "/v1/health")
    finally:
        with_connection.close()
    if health.get("extractor") != "synthetic-fixture":
        raise ValueError("benchmark requires LAB_EXTRACTOR=fixture")
    run = uuid.uuid4().hex[:12]
    gate = threading.Barrier(workers + 1)
    starts = []

    def worker(index):
        connection = connect()
        samples = []
        errors = 0
        counter = 0
        gate.wait()
        deadline = starts[0] + duration
        try:
            while time.perf_counter() < deadline:
                counter += 1
                panel = (
                    f"Patient: bench-{run}-{index}-{counter}\n"
                    "Draw date: 2025-04-17\nTests: CBC, BMP"
                )
                begin = time.perf_counter()
                try:
                    result = request(
                        connection, "POST", "/v1/panels", json.dumps({"text": panel})
                    )
                    while result["state"] == "pending_lis" and time.perf_counter() - begin < 5:
                        time.sleep(0.05)
                        result = request(connection, "GET", "/v1/panels/" + result["panelId"])
                    if result["state"] != "ordered" or not result["orderId"]:
                        raise RuntimeError("LIS order was not confirmed")
                except (OSError, KeyError, ValueError, RuntimeError, http.client.HTTPException):
                    errors += 1
                    connection.close()
                    connection = connect()
                else:
                    samples.append((time.perf_counter() - begin) * 1000)
        finally:
            connection.close()
        return samples, errors

    with ThreadPoolExecutor(max_workers=workers) as pool:
        futures = [pool.submit(worker, index) for index in range(workers)]
        starts.append(time.perf_counter())
        gate.wait()
        results = [future.result() for future in futures]
    samples = [sample for worker_samples, _ in results for sample in worker_samples]
    errors = sum(error_count for _, error_count in results)
    return {
        "mode": health["extractor"],
        "workers": workers,
        "duration_seconds": duration,
        "successful_lis_orders": len(samples),
        "errors": errors,
        "error_rate": errors / (len(samples) + errors),
        "p50_ms": percentile(samples, 0.50),
        "p95_ms": percentile(samples, 0.95),
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--base", default=os.getenv("LAB_URL", "http://127.0.0.1:3000"))
    parser.add_argument("--workers", type=int, default=100)
    parser.add_argument("--seconds", type=int, default=60)
    args = parser.parse_args()
    if args.workers < 1 or args.seconds < 1:
        parser.error("workers and seconds must be positive")
    print(json.dumps(benchmark(args.base, args.workers, args.seconds), indent=2))


if __name__ == "__main__":
    main()
