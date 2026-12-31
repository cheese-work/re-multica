"""Serve a private fixture and check the decoded OTLP payload on loopback."""
import gzip
import json
import sys
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from threading import Thread

PREFIX = "multica_"
SIGNALS = {
    "http_requests_total": ("sum", "status", "503"),
    "http_request_duration_seconds": ("histogram", "status", "503"),
    "agent_task_queue_wait_seconds": ("histogram", None, None),
    "agent_task_run_seconds": ("histogram", "terminal_status", "failed"),
    "agent_task_terminal_total": ("sum", "terminal_status", "failed"),
}
snapshot = Path(sys.argv[1]).read_bytes() if len(sys.argv) > 1 else None
scrapes = 0
exports = 0


def exposition():
    if snapshot is not None:
        return snapshot
    lines = ['unrelated_metric{key="PRIVATE_UNRELATED"} 1']
    for name, (kind, label, value) in SIGNALS.items():
        name = PREFIX + name
        lines += [f"# HELP {name} PRIVATE_HELP", f"# TYPE {name} {'counter' if kind == 'sum' else kind}"]
        for index in (1, 2):
            tags = (
                'user_id="PRIVATE_USER",workspace_id="PRIVATE_WORKSPACE",issue_id="PRIVATE_ISSUE",'
                'task_id="PRIVATE_TASK",prompt="PRIVATE_PROMPT",email="PRIVATE@example.test",key="phc_PRIVATE",'
                f'route="/issues/PRIVATE_{index}"'
            )
            if label:
                tags += f',{label}="{value}"'
            count = scrapes * index
            if kind == "sum":
                lines.append(f"{name}{{{tags}}} {count}")
            else:
                lines.extend([
                    f'{name}_bucket{{{tags},le="1"}} {count}',
                    f'{name}_bucket{{{tags},le="+Inf"}} {count}',
                    f"{name}_sum{{{tags}}} {count}",
                    f"{name}_count{{{tags}}} {count}",
                ])
        if kind == "sum":
            lines.append(f'{name}{{{label}="PRIVATE_BAD_VALUE"}} {scrapes}')
    return ("\n".join(lines) + "\n").encode()


def verify(body):
    assert b"PRIVATE" not in body, "private fixture data reached OTLP"
    series = set()
    prometheus_series = 0
    for resource in json.loads(body)["resourceMetrics"]:
        attrs = {a["key"]: a["value"]["stringValue"] for a in resource["resource"]["attributes"]}
        assert attrs == {"service.name": "multica-v2", "deployment.environment": "production"}, attrs.keys()
        assert not resource.get("schemaUrl")
        for scope in resource["scopeMetrics"]:
            assert scope["scope"] == {"name": "multica-v2"}, scope["scope"].keys()
            assert not scope.get("schemaUrl")
            for metric in scope["metrics"]:
                name = metric["name"].removeprefix(PREFIX)
                kind, label, _ = SIGNALS[name]
                assert not any(metric.get(key) for key in ("description", "unit", "metadata"))
                assert metric[kind]["aggregationTemporality"] == 1
                for point in metric[kind]["dataPoints"]:
                    assert not point.get("exemplars")
                    attrs = {a["key"]: a["value"]["stringValue"] for a in point.get("attributes", [])}
                    assert set(attrs) == ({label} if label else set()), attrs.keys()
                    if label == "status":
                        code = attrs[label]
                        assert len(code) == 3 and code.isascii() and code.isdigit() and code[0] in "12345"
                    elif label:
                        assert attrs[label] in {"completed", "failed", "cancelled", "blocked", "other"}
                    identity = (name, tuple(sorted(attrs.items())))
                    assert identity not in series, "duplicate output series"
                    series.add(identity)
                    prometheus_series += len(point.get("explicitBounds", [])) + 3 if kind == "histogram" else 1
                    if snapshot is None:
                        value = point["count"] if kind == "histogram" else point["asDouble"]
                        assert float(value) == 3, f"{name}: delta must sum both input series"
    assert {name for name, _ in series} == SIGNALS.keys()
    print(f"PASS: OTLP series={len(series)} points/day={len(series) * 1440} "
          f"Prometheus-equivalent series={prometheus_series} samples/day={prometheus_series * 1440}", flush=True)


class Handler(BaseHTTPRequestHandler):
    def log_message(self, *_):
        pass

    def do_GET(self):
        global scrapes
        scrapes += 1
        self.send_response(200)
        self.send_header("Content-Type", "text/plain; version=0.0.4")
        self.end_headers()
        self.wfile.write(exposition())

    def do_POST(self):
        global exports
        assert self.path == "/i/v1/metrics"
        assert self.headers["Authorization"] == "Bearer phc_fixture"
        body = self.rfile.read(int(self.headers["Content-Length"]))
        if self.headers.get("Content-Encoding") == "gzip":
            body = gzip.decompress(body)
        payload = json.loads(body)
        if not any(
            scope.get("metrics")
            for resource in payload.get("resourceMetrics", [])
            for scope in resource.get("scopeMetrics", [])
        ):
            assert not payload or set(payload) == {"resourceMetrics"}, payload.keys()
            self.send_response(200)
            self.end_headers()
            return
        exports += 1
        if exports == 1:
            print("receiver returned 503", flush=True)
            self.send_error(503)
            return
        try:
            verify(body)
        except (AssertionError, KeyError, ValueError) as error:
            print(f"FAIL: {type(error).__name__} {error}", flush=True)
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(b"{}")


source = ThreadingHTTPServer(("127.0.0.1", 9090), Handler)
receiver = ThreadingHTTPServer(("127.0.0.1", 4318), Handler)
Thread(target=source.serve_forever, daemon=True).start()
print("fixture ready", flush=True)
receiver.serve_forever()
