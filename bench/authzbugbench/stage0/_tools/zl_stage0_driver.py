#!/usr/bin/env python3
"""ZanziLancer CVE reproduction driver (stdlib only; run with python3 -I).

Executes a JSON plan of scenarios against ONE localhost engine over its HTTP API and writes every
request/response verbatim to a JSONL log. No decision is ever synthesised: the summary printed at the
end is derived from the logged responses only.

Usage:
  zl_stage0_driver.py --engine openfga|spicedb --base http://127.0.0.1:PORT --plan plan.json \
      --log out.jsonl --run-label LABEL [--token KEY] [--scenario NAME ...]

Plan format:
  {"scenarios": [{"name": str,
                  "model": <OpenFGA model JSON (openfga) | schema text (spicedb)>,
                  "tuples": [<native tuple objects>],
                  "steps": [{"label": str, "api": str, "body": {...}, "repeat": int}]}]}

openfga apis: check, batch_check, list_objects, streamed_list_objects
spicedb apis: check, lookup_resources, lookup_subjects
Placeholders "$STORE" / "$MODEL" in bodies are replaced (openfga).
"""

import argparse
import json
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

LOCAL_PREFIXES = ("http://127.0.0.1:", "http://localhost:")


def http(method, url, body=None, token=None, timeout=30):
    if not url.startswith(LOCAL_PREFIXES):
        raise SystemExit(f"refusing non-localhost target: {url}")
    data = None if body is None else json.dumps(body).encode()
    req = urllib.request.Request(url, data=data, method=method)
    req.add_header("Content-Type", "application/json")
    if token:
        req.add_header("Authorization", f"Bearer {token}")
    t0 = time.monotonic()
    try:
        with urllib.request.urlopen(req, timeout=timeout) as r:
            status, raw = r.status, r.read().decode()
    except urllib.error.HTTPError as e:
        status, raw = e.code, e.read().decode()
    dt = round((time.monotonic() - t0) * 1000, 3)
    return status, raw, dt


def parse(raw):
    raw = raw.strip()
    if not raw:
        return None
    try:
        return json.loads(raw)
    except json.JSONDecodeError:
        # streaming endpoints return newline-delimited JSON objects
        out = []
        for line in raw.splitlines():
            line = line.strip()
            if line:
                out.append(json.loads(line))
        return {"_ndjson": out}


def subst(obj, env):
    s = json.dumps(obj)
    for k, v in env.items():
        s = s.replace(k, v)
    return json.loads(s)


def summarise(engine, api, status, resp):
    """Return a short verdict string derived only from the response body."""
    if status != 200:
        msg = (resp or {}).get("message") if isinstance(resp, dict) else None
        return f"HTTP{status}:{(msg or '')[:80]}"
    if engine == "openfga":
        if api == "check":
            return "ALLOW" if resp.get("allowed") else "DENY"
        if api == "batch_check":
            res = resp.get("result", {})
            return ";".join(
                f"{cid}={'ALLOW' if r.get('allowed') else ('ERR' if r.get('error') else 'DENY')}"
                for cid, r in sorted(res.items())
            )
        if api == "list_objects":
            return "[" + ",".join(sorted(resp.get("objects", []))) + "]"
        if api == "streamed_list_objects":
            items = resp.get("_ndjson", [resp]) if isinstance(resp, dict) else []
            objs = sorted(i.get("result", {}).get("object", "") for i in items if "result" in i)
            errs = [i["error"] for i in items if "error" in i]
            return "[" + ",".join(objs) + "]" + (f" ERR{errs}" if errs else "")
    if engine == "spicedb":
        if api == "check":
            p = resp.get("permissionship", "")
            return {
                "PERMISSIONSHIP_HAS_PERMISSION": "ALLOW",
                "PERMISSIONSHIP_NO_PERMISSION": "DENY",
                "PERMISSIONSHIP_CONDITIONAL_PERMISSION": "COND",
            }.get(p, p)
        if api in ("lookup_resources", "lookup_subjects"):
            items = resp.get("_ndjson", [resp]) if isinstance(resp, dict) else []
            key = "resourceObjectId" if api == "lookup_resources" else None
            ids = []
            for i in items:
                r = i.get("result")
                if not r:
                    continue
                if key:
                    ids.append(r.get(key))
                else:
                    ids.append(r.get("subject", {}).get("subjectObjectId"))
            errs = [i["error"] for i in items if "error" in i]
            return "[" + ",".join(sorted(ids)) + "]" + (f" ERR{errs}" if errs else "")
    return "?"


class Logger:
    def __init__(self, path, run_label, engine, base):
        self.f = open(path, "w")
        self.seq = 0
        self.ctx = {"run_label": run_label, "engine": engine, "base": base}

    def log(self, **kw):
        self.seq += 1
        rec = {"seq": self.seq, **self.ctx, **kw}
        self.f.write(json.dumps(rec, sort_keys=True) + "\n")
        self.f.flush()
        return rec


def run_openfga(args, plan, lg, rows):
    base = args.base
    for sc in plan["scenarios"]:
        if args.scenario and sc["name"] not in args.scenario:
            continue
        st, raw, dt = http("POST", f"{base}/stores", {"name": f"zl-{sc['name']}"[:64]})
        resp = parse(raw)
        lg.log(
            scenario=sc["name"],
            phase="setup",
            api="create_store",
            request={"name": f"zl-{sc['name']}"[:64]},
            status=st,
            response=resp,
            ms=dt,
        )
        store = resp["id"]
        st, raw, dt = http("POST", f"{base}/stores/{store}/authorization-models", sc["model"])
        resp = parse(raw)
        lg.log(
            scenario=sc["name"], phase="setup", api="write_model", request=sc["model"], status=st, response=resp, ms=dt
        )
        if st != 201 and st != 200:
            raise SystemExit(f"model write failed: {raw}")
        model = resp["authorization_model_id"]
        env = {"$STORE": store, "$MODEL": model}
        if sc.get("tuples"):
            body = {"writes": {"tuple_keys": sc["tuples"]}, "authorization_model_id": model}
            st, raw, dt = http("POST", f"{base}/stores/{store}/write", body)
            lg.log(
                scenario=sc["name"],
                phase="setup",
                api="write_tuples",
                request=body,
                status=st,
                response=parse(raw),
                ms=dt,
            )
            if st != 200:
                raise SystemExit(f"tuple write failed: {raw}")
        paths = {
            "check": "check",
            "batch_check": "batch-check",
            "list_objects": "list-objects",
            "streamed_list_objects": "streamed-list-objects",
        }
        for step in sc["steps"]:
            body = subst(step["body"], env)
            body.setdefault("authorization_model_id", model)
            for k in range(1, step.get("repeat", 3) + 1):
                st, raw, dt = http("POST", f"{base}/stores/{store}/{paths[step['api']]}", body)
                resp = parse(raw)
                verdict = summarise("openfga", step["api"], st, resp)
                lg.log(
                    scenario=sc["name"],
                    phase="query",
                    label=step["label"],
                    api=step["api"],
                    repeat_index=k,
                    request=body,
                    status=st,
                    response=resp,
                    ms=dt,
                    verdict=verdict,
                )
                rows.append((sc["name"], step["label"], k, verdict))


def run_spicedb(args, plan, lg, rows):
    base, tok = args.base, args.token
    for sc in plan["scenarios"]:
        if args.scenario and sc["name"] not in args.scenario:
            continue
        body = {"schema": sc["model"]}
        st, raw, dt = http("POST", f"{base}/v1/schema/write", body, tok)
        resp = parse(raw)
        lg.log(scenario=sc["name"], phase="setup", api="write_schema", request=body, status=st, response=resp, ms=dt)
        if st != 200:
            raise SystemExit(f"schema write failed: {raw}")
        token = None
        if sc.get("tuples"):
            body = {"updates": [{"operation": "OPERATION_TOUCH", "relationship": r} for r in sc["tuples"]]}
            st, raw, dt = http("POST", f"{base}/v1/relationships/write", body, tok)
            resp = parse(raw)
            lg.log(
                scenario=sc["name"],
                phase="setup",
                api="write_relationships",
                request=body,
                status=st,
                response=resp,
                ms=dt,
            )
            if st != 200:
                raise SystemExit(f"relationship write failed: {raw}")
            token = resp.get("writtenAt", {}).get("token")
        paths = {
            "check": "/v1/permissions/check",
            "lookup_resources": "/v1/permissions/resources",
            "lookup_subjects": "/v1/permissions/subjects",
        }
        for step in sc["steps"]:
            body = json.loads(json.dumps(step["body"]))
            body.setdefault("consistency", {"fullyConsistent": True})
            for k in range(1, step.get("repeat", 3) + 1):
                st, raw, dt = http("POST", base + paths[step["api"]], body, tok)
                resp = parse(raw)
                verdict = summarise("spicedb", step["api"], st, resp)
                lg.log(
                    scenario=sc["name"],
                    phase="query",
                    label=step["label"],
                    api=step["api"],
                    repeat_index=k,
                    request=body,
                    status=st,
                    response=resp,
                    ms=dt,
                    verdict=verdict,
                    written_at=token,
                )
                rows.append((sc["name"], step["label"], k, verdict))


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--engine", required=True, choices=["openfga", "spicedb"])
    ap.add_argument("--base", required=True)
    ap.add_argument("--plan", required=True)
    ap.add_argument("--log", required=True)
    ap.add_argument("--run-label", required=True)
    ap.add_argument("--token")
    ap.add_argument("--scenario", action="append")
    args = ap.parse_args()
    plan = json.load(open(args.plan))
    lg = Logger(args.log, args.run_label, args.engine, args.base)
    rows = []
    (run_openfga if args.engine == "openfga" else run_spicedb)(args, plan, lg, rows)
    print(f"# {args.run_label}  (derived from {args.log})")
    for sc, label, k, v in rows:
        print(f"{sc:28s} {label:44s} k={k} {v}")


if __name__ == "__main__":
    sys.exit(main())
