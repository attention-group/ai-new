package main

import (
	"strings"
	"unicode/utf8"
)

const maxConsultationSections = 240

type consultationSection struct {
	Title string `json:"title"`
	Level int    `json:"level"`
	Start int    `json:"start_line"`
	End   int    `json:"end_line"`
}

type consultationHeading struct {
	title       string
	level, line int
}

// The outline points into the exact source text. Sections end at the next
// visible heading, so selecting one never imports text from a neighboring
// heading or from an example that merely looks like Markdown structure.
func consultationOutline(content string) ([]consultationSection, bool) {
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	headings := make([]consultationHeading, 0)
	var fence byte
	fenceLength := 0
	for i, line := range lines {
		trimmed := strings.TrimLeft(line, " ")
		if len(line)-len(trimmed) > 3 {
			continue
		}
		if marker, length := consultationFence(trimmed); length > 0 {
			if fence == 0 {
				fence, fenceLength = marker, length
			} else if marker == fence && length >= fenceLength && strings.TrimSpace(trimmed[length:]) == "" {
				fence, fenceLength = 0, 0
			}
			continue
		}
		if fence != 0 {
			continue
		}
		title, level := consultationATX(trimmed)
		if title == "" && i+1 < len(lines) && strings.TrimSpace(line) != "" {
			level = consultationSetext(strings.TrimSpace(lines[i+1]))
			if level > 0 {
				title = strings.TrimSpace(line)
			}
		}
		if title != "" {
			headings = append(headings, consultationHeading{title: title, level: level, line: i + 1})
			if len(headings) > maxConsultationSections+1 {
				break
			}
		}
	}
	outline := make([]consultationSection, 0, min(len(headings)+1, maxConsultationSections))
	if len(headings) == 0 {
		return outline, false
	}
	intro := 0
	if first := headings[0].line; first > 1 && strings.TrimSpace(strings.Join(lines[:first-1], "\n")) != "" {
		outline = append(outline, consultationSection{Title: "文首", Start: 1, End: first - 1})
		intro = 1
	}
	for i, heading := range headings {
		if len(outline) == maxConsultationSections {
			break
		}
		end := len(lines)
		if i+1 < len(headings) {
			end = headings[i+1].line - 1
		}
		title := heading.title
		if utf8.RuneCountInString(title) > 120 {
			title = string([]rune(title)[:119]) + "…"
		}
		outline = append(outline, consultationSection{Title: title, Level: heading.level, Start: heading.line, End: end})
	}
	return outline, len(headings)+intro > len(outline)
}

func consultationFence(line string) (byte, int) {
	if len(line) < 3 || (line[0] != '~' && line[0] != 96) {
		return 0, 0
	}
	end := 1
	for end < len(line) && line[end] == line[0] {
		end++
	}
	if end < 3 {
		return 0, 0
	}
	return line[0], end
}

func consultationATX(line string) (string, int) {
	level := 0
	for level < len(line) && line[level] == '#' {
		level++
	}
	if level == 0 || level > 6 || level == len(line) || (line[level] != ' ' && line[level] != '\t') {
		return "", 0
	}
	title := strings.TrimSpace(line[level:])
	withoutHashes := strings.TrimRight(title, "#")
	if withoutHashes != title && strings.HasSuffix(withoutHashes, " ") {
		title = strings.TrimSpace(withoutHashes)
	}
	return title, level
}

func consultationSetext(line string) int {
	if len(line) < 3 {
		return 0
	}
	switch strings.Trim(line, string(line[0])) {
	case "":
		if line[0] == '=' {
			return 1
		}
		if line[0] == '-' {
			return 2
		}
	}
	return 0
}
