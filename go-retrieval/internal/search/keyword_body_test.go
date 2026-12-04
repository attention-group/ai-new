package search

import (
	"reflect"
	"strings"
	"testing"
)

func TestKeywordSearchMatchesAdjacentHanInBody(t *testing.T) {
	docs := []Document{
		{ID: "match", Title: "操作手册", Content: "执行灰度回滚前请暂停作业。", Keywords: []string{"运维"}},
		{ID: "punctuation", Title: "附录", Content: "灰。度。回。滚。"},
		{ID: "whitespace", Title: "附录", Content: "灰 度 回 滚"},
		{ID: "alphanumeric", Title: "附录", Content: "灰2度API回1滚"},
		{ID: "filler", Title: "附录", Content: "这项任务怎么做？"},
		{ID: "refund", Title: "退款申请流程"},
		{ID: "activation", Title: "激活码常见问题"},
	}

	got := KeywordSearch("请问灰度回滚怎么做？", docs, len(docs))
	if len(got) != 1 || got[0].ID != "match" || got[0].MatchType != MatchKeyword {
		t.Fatalf("expected the adjacent body phrase only, got %+v", got)
	}
	if got := KeywordSearch("灰", docs, len(docs)); len(got) != 0 {
		t.Fatalf("expected no match for a body-only single character, got %+v", got)
	}
}

func TestKeywordSearchRejectsGenericBodySymptoms(t *testing.T) {
	docs := []Document{
		{ID: "usb", Title: "操作手册", Content: "USB 接口无法连接时请重启设备。"},
	}

	for _, query := range []string{"无法导入 PDF", "打印机无法连接", "VPN无法连接"} {
		if got := KeywordSearch(query, docs, len(docs)); len(got) != 0 {
			t.Fatalf("%q: expected no match from generic symptoms alone, got %+v", query, got)
		}
	}
	if got := KeywordSearch("接口", docs, len(docs)); len(got) != 1 || got[0].ID != "usb" {
		t.Fatalf("expected a standalone two-character query to match, got %+v", got)
	}
}

func TestKeywordSearchKeepsLatinRankingWithoutHanBodyMatch(t *testing.T) {
	docs := []Document{
		{ID: "a", Title: "附录", Content: "Export2 Export2 " + strings.Repeat("远程管理工作台", 20)},
		{ID: "b", Title: "附录", Content: "Export2"},
	}

	plain := KeywordSearch("Export2", docs, len(docs))
	if len(plain) != 2 || plain[0].ID != "a" {
		t.Fatalf("expected the repeated term to rank first, got %+v", plain)
	}
	for _, query := range []string{"请问 Export2", "图层样式 Export2"} {
		if mixed := KeywordSearch(query, docs, len(docs)); !reflect.DeepEqual(plain, mixed) {
			t.Fatalf("%q: expected the same ranking and scores, got plain=%+v mixed=%+v", query, plain, mixed)
		}
	}
}

func TestKeywordSearchMatchesHanBodyWithoutLegacyTokens(t *testing.T) {
	docs := []Document{
		{ID: "match", Title: "—", Content: "执行灰度回滚。"},
	}

	if got := KeywordSearch("灰度回滚", docs, len(docs)); len(got) != 1 || got[0].ID != "match" {
		t.Fatalf("expected the body phrase with no other tokenized fields, got %+v", got)
	}
	if got := KeywordSearch("灰度 Ω", docs, len(docs)); len(got) != 0 {
		t.Fatalf("expected a mixed-language query to require more evidence, got %+v", got)
	}
}

func TestKeywordSearchRequiresExactASCIIWordForHanBodyBonus(t *testing.T) {
	docs := []Document{
		{ID: "title", Title: "VPN", Content: "接口无法连接时重启。"},
		{ID: "keyword", Title: "资料", Keywords: []string{"vpn"}, Content: "接口无法连接时重启。"},
		{ID: "body", Title: "资料", Content: "vpn 接口无法连接时重启。"},
		{ID: "decoy", Title: "VPN2", Content: "接口无法连接时重启。"},
	}

	mixed := KeywordSearch("VPN无法连接", docs, len(docs))
	if len(mixed) != 3 {
		t.Fatalf("expected the three records with the exact ASCII word, got %+v", mixed)
	}
	for _, hit := range mixed {
		if hit.ID == "decoy" {
			t.Fatalf("expected the exact ASCII word, got %+v", mixed)
		}
	}
}
