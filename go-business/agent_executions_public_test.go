package main

import (
	"testing"
	"time"
)

func TestExecutionTimingSeparatesFirstContentFromCompletion(t *testing.T) {
	first := 6.5
	answer := "答复"
	record := executionFromReply(agentReply{Reply: &answer, FirstContentMS: &first}, "stream", time.Now().Add(-100*time.Millisecond))
	value := firstContentTiming(record.Events)
	if value == nil || *value != first || record.DurationMS < 100 {
		t.Fatalf("first=%v duration=%v", value, record.DurationMS)
	}
	plain := executionFromReply(agentReply{Reply: &answer}, "reply", time.Now())
	if value := firstContentTiming(plain.Events); value == nil || *value != plain.DurationMS {
		t.Fatalf("first content on plain reply should equal completion: %+v", plain)
	}
	if value := firstContentTiming([]any{map[string]any{"kind": "retrieval"}}); value != nil {
		t.Fatalf("old records should have no first-content measurement: %v", *value)
	}
	got := timingSummary([]float64{80, 1, 2, 3, 10})
	if got["samples"] != 5 || got["p50_ms"] != float64(3) || got["p95_ms"] != float64(80) {
		t.Fatalf("unexpected percentile summary: %v", got)
	}
}
