"""Evaluate reviewed support conversations from SSE replay or a saved observation set."""

import argparse
import json
import math
import os
from pathlib import Path
from time import monotonic
from typing import Annotated, Literal
from urllib.error import HTTPError, URLError
from urllib.parse import urlsplit
from urllib.request import HTTPRedirectHandler, Request, build_opener

from pydantic import BaseModel, ConfigDict, Field, ValidationError, model_validator


class Record(BaseModel):
    model_config = ConfigDict(extra="forbid", strict=True)


Nonempty = Annotated[str, Field(min_length=1)]
Milliseconds = Annotated[float, Field(ge=0, allow_inf_nan=False)]


class Turn(Record):
    question: Nonempty
    expected_source_ids: list[Nonempty] = Field(default_factory=list)
    expected_fragments: list[Nonempty] = Field(default_factory=list)
    expect_no_sources: bool = False
    expect_handoff: bool | None = None

    @model_validator(mode="after")
    def check_expectations(self):
        if self.expect_no_sources and self.expected_source_ids:
            raise ValueError("无来源用例不能同时要求命中来源")
        if not (self.expected_source_ids or self.expected_fragments or self.expect_no_sources or self.expect_handoff is not None):
            raise ValueError("每轮须提供至少一个可核对的预期")
        return self


class Case(Record):
    id: Nonempty
    origin: Literal["regression", "negative_feedback", "handoff"]
    edition_id: Nonempty
    turns: list[Turn] = Field(min_length=1)


class Dataset(Record):
    cases: list[Case] = Field(min_length=1)

    @model_validator(mode="after")
    def unique_cases(self):
        if len({case.id for case in self.cases}) != len(self.cases):
            raise ValueError("评测用例 ID 重复")
        return self


class Observation(Record):
    case_id: Nonempty
    turn: int = Field(ge=1)
    reply: Nonempty
    edition_id: str
    source_ids: list[str]
    suggest_ticket: bool
    first_content_ms: Milliseconds | None = None
    total_ms: Milliseconds | None = None

    @model_validator(mode="after")
    def check_timings(self):
        if self.first_content_ms is not None and self.total_ms is not None and self.first_content_ms > self.total_ms:
            raise ValueError("首段正文耗时不能超过完成耗时")
        return self


def summary(values):
    ordered = sorted(value for value in values if value is not None)
    if not ordered:
        return {"samples": 0, "p50_ms": None, "p95_ms": None}
    return {"samples": len(ordered), "p50_ms": ordered[math.ceil(.50 * len(ordered)) - 1],
            "p95_ms": ordered[math.ceil(.95 * len(ordered)) - 1]}


def evaluate(dataset, observations):
    results = {(item.case_id, item.turn): item for item in observations}
    expected_keys = {(case.id, index) for case in dataset.cases for index in range(1, len(case.turns) + 1)}
    if len(results) != len(observations) or results.keys() != expected_keys:
        raise ValueError("观察记录须与用例轮次一一对应")
    turns = []
    for case in dataset.cases:
        for index, expected in enumerate(case.turns, 1):
            item = results[case.id, index]
            checks = {"edition": item.edition_id == case.edition_id}
            if expected.expected_source_ids:
                checks["citations"] = set(expected.expected_source_ids).issubset(item.source_ids)
            if expected.expected_fragments:
                checks["answer_fragments"] = all(fragment.casefold() in item.reply.casefold() for fragment in expected.expected_fragments)
            if expected.expect_no_sources:
                checks["no_sources"] = not item.source_ids
            if expected.expect_handoff is not None:
                checks["handoff"] = item.suggest_ticket == expected.expect_handoff
            turns.append({"case_id": case.id, "origin": case.origin, "turn": index,
                          "checks": checks, "passed": all(checks.values())})
    return {"turns": turns, "passed": sum(row["passed"] for row in turns), "total": len(turns),
            "first_content": summary(item.first_content_ms for item in observations),
            "completion": summary(item.total_ms for item in observations)}


def read_stream(response, clock=monotonic):
    """Return the completed payload and timestamps of the first visible text and done frame."""
    event, data = "", []
    sources, first_at = [], None
    for raw in response:
        line = raw.decode("utf-8").rstrip("\r\n")
        if line.startswith("event:"):
            event = line.partition(":")[2].strip()
        elif line.startswith("data:"):
            data.append(line.partition(":")[2].lstrip())
        elif not line and data:
            payload = json.loads("\n".join(data))
            if event == "error":
                raise ValueError("问答流返回错误事件")
            if event == "retrieval":
                sources = payload.get("sources") or []
            elif event == "delta" and first_at is None and str(payload.get("text", "")).strip():
                first_at = clock()
            elif event == "done":
                ended = clock()
                return payload, sources, first_at if first_at is not None else ended, ended
            event, data = "", []
    raise ValueError("问答流未返回完成事件")


class NoRedirect(HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        return None


def replay(dataset, base_url, token):
    url = urlsplit(base_url)
    if url.scheme not in ("http", "https") or not url.hostname or url.username or url.query or url.fragment:
        raise ValueError("请提供明确的 HTTP(S) 测试环境地址")
    client = build_opener(NoRedirect())

    def post(path, payload):
        return client.open(Request(base_url.rstrip("/") + path, json.dumps(payload).encode(),
                                   {"Authorization": f"Bearer {token}", "Content-Type": "application/json"}), timeout=120)

    observations = []
    for case in dataset.cases:
        with post("/api/conversations", {}) as response:
            conversation = json.load(response)["id"]
        for index, expected in enumerate(case.turns, 1):
            started = monotonic()
            with post("/api/chat/stream", {"conversation_id": conversation, "edition_id": case.edition_id,
                                           "message": expected.question}) as response:
                if response.headers.get_content_type() != "text/event-stream":
                    raise ValueError("问答接口未返回 SSE")
                payload, sources, first, ended = read_stream(response)
            observations.append(Observation(case_id=case.id, turn=index, reply=payload["reply"],
                                            edition_id=payload.get("edition_id", ""),
                                            source_ids=[value["id"] for value in sources if value.get("id")],
                                            suggest_ticket=payload.get("suggest_ticket", False),
                                            first_content_ms=(first - started) * 1000, total_ms=(ended - started) * 1000))
    return observations


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("dataset", type=Path)
    mode = parser.add_mutually_exclusive_group(required=True)
    mode.add_argument("--observations", type=Path, help="保存的问答观察记录 JSON 数组")
    mode.add_argument("--base-url", help="使用测试客户账号的隔离测试环境")
    args = parser.parse_args()
    try:
        dataset = Dataset.model_validate_json(args.dataset.read_bytes())
        if args.observations:
            observations = [Observation.model_validate(value) for value in json.loads(args.observations.read_bytes())]
        else:
            token = os.getenv("AI_NEW_EVAL_TOKEN")
            if not token:
                raise ValueError("在线回放须设置 AI_NEW_EVAL_TOKEN")
            observations = replay(dataset, args.base_url, token)
        report = evaluate(dataset, observations)
    except ValidationError as exc:
        parser.exit(2, f"评测输入有 {exc.error_count()} 处格式错误。\n")
    except HTTPError as exc:
        parser.exit(2, f"回放接口返回 HTTP {exc.code}。\n")
    except (OSError, URLError, KeyError, ValueError) as exc:
        parser.exit(2, f"评测失败：{exc}\n")
    print(json.dumps(report, ensure_ascii=False, indent=2))
    return int(report["passed"] != report["total"])


if __name__ == "__main__":
    raise SystemExit(main())
