import pytest

from backend.evaluation.support_answers import Dataset, Observation, evaluate, main, read_stream


def test_reviewed_multiturn_case_checks_citations_edition_and_fallback():
    dataset = Dataset.model_validate({"cases": [{"id": "review-1", "origin": "negative_feedback", "edition_id": "pg-18",
        "turns": [{"question": "怎么检查升级？", "expected_source_ids": ["manual"], "expected_fragments": ["pg_upgrade"]},
                  {"question": "可以确定我的环境都兼容吗？", "expect_no_sources": True, "expect_handoff": True}]}]})
    first = Observation(case_id="review-1", turn=1, reply="先运行 PG_UPGRADE --check", edition_id="pg-18",
                        suggest_ticket=False, source_ids=["manual"], first_content_ms=30, total_ms=60)
    second = Observation(case_id="review-1", turn=2, reply="暂时无法确定", edition_id="pg-18",
                         suggest_ticket=True, source_ids=[], first_content_ms=40, total_ms=90)
    report = evaluate(dataset, [first, second])
    assert report["passed"] == report["total"] == 2
    assert report["first_content"] == {"samples": 2, "p50_ms": 30, "p95_ms": 40}
    assert report["completion"]["p95_ms"] == 90
    assert "pg_upgrade" not in str(report).casefold()
    wrong = second.model_copy(update={"edition_id": "pg-17", "source_ids": ["irrelevant"], "suggest_ticket": False})
    assert evaluate(dataset, [first, wrong])["turns"][1]["checks"] == {
        "edition": False, "no_sources": False, "handoff": False}
    with pytest.raises(ValueError, match="一一对应"):
        evaluate(dataset, [first, first])


def test_sse_timing_ignores_metadata_and_waits_for_visible_text():
    clock = iter([1.2, 1.7]).__next__
    wire = (b'event: retrieval\r\ndata: {"sources":[{"id":"a"}]}\r\n\r\n'
            b'event: delta\ndata: {"text":" "}\n\n'
            b'event: delta\ndata: {"text":"hello"}\n\n'
            b'event: done\ndata: {"reply":"hello"}\n\n')
    assert read_stream(wire.splitlines(keepends=True), clock) == ({"reply": "hello"}, [{"id": "a"}], 1.2, 1.7)
    with pytest.raises(ValueError, match="未返回完成事件"):
        read_stream(wire.splitlines(keepends=True)[:-3], iter([1.2]).__next__)


def test_offline_cli_returns_failure_for_a_regression(tmp_path, monkeypatch, capsys):
    dataset = tmp_path / "dataset.json"
    dataset.write_text('{"cases":[{"id":"fallback","origin":"handoff","edition_id":"v1",'
                       '"turns":[{"question":"question","expect_handoff":true}]}]}')
    observations = tmp_path / "observations.json"
    observations.write_text('[{"case_id":"fallback","turn":1,"reply":"answer","edition_id":"v1",'
                            '"source_ids":[],"suggest_ticket":false}]')
    monkeypatch.setattr("sys.argv", ["evaluate", str(dataset), "--observations", str(observations)])
    assert main() == 1
    assert '"handoff": false' in capsys.readouterr().out
