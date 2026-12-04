package search

import (
	"iter"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// tokenize 切分词元：中文按单字、英文与数字按连续串，其余字符作为分隔符。
//
// 中文单字只用于匹配标题与关键词。正文另按连续汉字片段匹配。
func tokenize(text string) []string {
	var tokens []string
	var buf []rune

	flush := func() {
		if len(buf) > 0 {
			tokens = append(tokens, strings.ToLower(string(buf)))
			buf = buf[:0]
		}
	}

	for _, r := range text {
		switch {
		case unicode.Is(unicode.Han, r):
			// 中文按单字切分
			flush()
			tokens = append(tokens, string(r))
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			buf = append(buf, r)
		default:
			flush()
		}
	}
	flush()
	return tokens
}

// isSingleHan 判断词元是否为单个汉字。
func isSingleHan(token string) bool {
	rs := []rune(token)
	return len(rs) == 1 && unicode.Is(unicode.Han, rs[0])
}

// hanNgrams 逐个返回正文片段，与 Python 使用相同的基本汉字区间。
func hanNgrams(text string, width int) iter.Seq[string] {
	return func(yield func(string) bool) {
		runLength := 0
		for offset, current := range text {
			if current < '\u4e00' || current > '\u9fff' {
				runLength = 0
				continue
			}
			runLength++
			if runLength >= width {
				characterBytes := utf8.RuneLen(current)
				end := offset + characterBytes
				if !yield(text[end-width*characterBytes : end]) {
					return
				}
			}
		}
	}
}

var asciiWordRE = regexp.MustCompile(`[a-zA-Z0-9]+`)

// asciiWords 提取至少包含一个字母的 ASCII 词元，用于识别显式关键词。
func asciiWords(text string) iter.Seq[string] {
	return func(yield func(string) bool) {
		remaining := text
		for match := asciiWordRE.FindStringIndex(remaining); match != nil; match = asciiWordRE.FindStringIndex(remaining) {
			word := strings.ToLower(remaining[match[0]:match[1]])
			if strings.ContainsAny(word, "abcdefghijklmnopqrstuvwxyz") && !yield(word) {
				return
			}
			remaining = remaining[match[1]:]
		}
	}
}

// documentTokens 组装正文、标题与关键词的 BM25 词元。
func documentTokens(doc Document) []string {
	tokens := make([]string, 0, 64)

	for _, token := range tokenize(doc.Content) {
		if isSingleHan(token) {
			continue
		}
		tokens = append(tokens, token)
	}

	// 标题与关键词是人工标注的强信号，重复计入提高权重
	titleTokens := tokenize(doc.Title)
	for _, kw := range doc.Keywords {
		tokens = append(tokens, tokenize(kw)...)
	}
	tokens = append(tokens, titleTokens...)
	tokens = append(tokens, titleTokens...)
	return tokens
}
