package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf8"
)

const evidenceProbeBase uint64 = 257

const (
	evidenceProbeBytes    = 24
	evidenceNeighborBytes = 128
	evidenceRelocateLimit = 8 << 20
)

type relocationAnchor struct {
	Start        int    `json:"start"`
	End          int    `json:"end"`
	Digest       string `json:"digest"`
	PrefixProbe  string `json:"prefix_probe"`
	BeforeBytes  int    `json:"before_bytes"`
	BeforeDigest string `json:"before_digest"`
	AfterBytes   int    `json:"after_bytes"`
	AfterDigest  string `json:"after_digest"`
}

func digestMatchesEvidence(text, digest string) bool {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:]) == digest
}

func validEvidenceNeighbor(length int, digest string) bool {
	if length == 0 {
		return digest == ""
	}
	return length > 0 && length <= evidenceNeighborBytes && len(digest) == sha256.Size*2
}

func (anchor relocationAnchor) matchesNeighbors(content string, start, end int) bool {
	if start < anchor.BeforeBytes || len(content)-end < anchor.AfterBytes {
		return false
	}
	if anchor.BeforeBytes > 0 && !digestMatchesEvidence(content[start-anchor.BeforeBytes:start], anchor.BeforeDigest) {
		return false
	}
	if anchor.AfterBytes > 0 && !digestMatchesEvidence(content[end:end+anchor.AfterBytes], anchor.AfterDigest) {
		return false
	}
	// A whitespace-only neighbor cannot distinguish an identical step in a different section.
	context := content[start-anchor.BeforeBytes:start] + content[end:end+anchor.AfterBytes]
	return len(strings.TrimSpace(context)) >= 12
}

// A moved excerpt must match the original bytes and its immediate context exactly.
// The rolling probe filters candidates in linear time; SHA-256 decides every match.
func relocateEvidencePassage(content string, raw json.RawMessage) (start, end int, ok bool) {
	if len(content) == 0 || len(content) > evidenceRelocateLimit {
		return 0, 0, false
	}
	var anchor relocationAnchor
	if json.Unmarshal(raw, &anchor) != nil || anchor.Start < 0 || anchor.End <= anchor.Start ||
		len(anchor.Digest) != sha256.Size*2 || len(anchor.PrefixProbe) != 16 ||
		!validEvidenceNeighbor(anchor.BeforeBytes, anchor.BeforeDigest) ||
		!validEvidenceNeighbor(anchor.AfterBytes, anchor.AfterDigest) {
		return 0, 0, false
	}
	length := anchor.End - anchor.Start
	if length > 4096 || length > len(content) || anchor.BeforeBytes+anchor.AfterBytes < 12 {
		return 0, 0, false
	}
	probe, err := strconv.ParseUint(anchor.PrefixProbe, 16, 64)
	if err != nil {
		return 0, 0, false
	}
	width := min(length, evidenceProbeBytes)
	power := uint64(1)
	window := uint64(0)
	for index := 0; index < width; index++ {
		if index > 0 {
			power *= evidenceProbeBase
		}
		window = window*evidenceProbeBase + uint64(content[index]) + 1
	}
	match := -1
	for candidate := 0; candidate+length <= len(content); candidate++ {
		limit := candidate + length
		if window == probe && utf8.RuneStart(content[candidate]) &&
			(limit == len(content) || utf8.RuneStart(content[limit])) &&
			anchor.matchesNeighbors(content, candidate, limit) &&
			digestMatchesEvidence(content[candidate:limit], anchor.Digest) {
			if match >= 0 {
				return 0, 0, false
			}
			match = candidate
		}
		if candidate+length < len(content) {
			window -= (uint64(content[candidate]) + 1) * power
			window = window*evidenceProbeBase + uint64(content[candidate+width]) + 1
		}
	}
	if match < 0 {
		return 0, 0, false
	}
	return match, match + length, true
}
