package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestEvidenceRelocatesOnlyExactExcerptWithMatchingContext(t *testing.T) {
	before := "## 顾客应先核对共享配置。\n"
	excerpt := "🔎 检查共享目录权限。\n请咨询负责网络共享的管理员。"
	after := "\n此规则仅适用于专业版。"
	original := before + excerpt + after

	var probe uint64
	for _, char := range []byte(excerpt)[:min(len(excerpt), evidenceProbeBytes)] {
		probe = probe*evidenceProbeBase + uint64(char) + 1
	}
	digest := func(value string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(value))) }
	fields := relocationAnchor{
		Start: len(before), End: len(before) + len(excerpt), Digest: digest(excerpt),
		PrefixProbe: fmt.Sprintf("%016x", probe), BeforeBytes: len(before), BeforeDigest: digest(before),
		AfterBytes: len(after), AfterDigest: digest(after),
	}
	raw, err := json.Marshal(struct {
		relocationAnchor
		DocumentDigest string `json:"document_digest"`
	}{fields, digest(original)})
	if err != nil {
		t.Fatal(err)
	}

	t.Run("copy at original byte offset cannot override the verified section", func(t *testing.T) {
		wrongHeading := strings.Repeat("x", len(before)-1) + "\n"
		changed := wrongHeading + excerpt + "\n" + original
		var item answerEvidenceItem
		item.matchPassage(changed, raw)
		if item.Status != "matched" || !item.Relocated || item.Line <= 2 || !strings.HasSuffix(item.Before, before) {
			t.Fatalf("wanted the relocated original section, got %+v", item)
		}
		item = answerEvidenceItem{}
		item.matchPassage(wrongHeading+excerpt+after, raw)
		if item.Status != "changed" || item.Excerpt != "" {
			t.Fatalf("repeated text in a different section cannot verify the old citation: %+v", item)
		}
	})

	for _, tc := range []struct {
		name string
		text string
		want int
	}{
		{"moved by introduction", "新增概述。\n" + original, len("新增概述。\n") + len(before)},
		{"identical text under an unrelated heading", "## 另一个错误。\n" + excerpt + "\n" + original, len("## 另一个错误。\n"+excerpt+"\n") + len(before)},
		{"duplicate context is ambiguous", original + "\n\n" + original, -1},
		{"edited excerpt", strings.Replace(original, "检查共享目录权限", "取消共享目录", 1), -1},
		{"only wrong section survives", "## 另一个错误。\n" + excerpt + after, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start, end, ok := relocateEvidencePassage(tc.text, raw)
			if tc.want < 0 {
				if ok {
					t.Fatalf("unexpected anchor at %d:%d", start, end)
				}
			} else if !ok || start != tc.want || tc.text[start:end] != excerpt {
				t.Fatalf("wanted exact passage at %d, got %d:%d (matched=%v)", tc.want, start, end, ok)
			}
		})
	}
}
