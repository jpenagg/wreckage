package analyze

import (
	"strings"
	"time"

	"github.com/jpenagg/wreckage/internal/model"
)

var errorKeywords = []string{
	"panic:",
	"fatal",
	"exception",
	"traceback",
	"segmentation fault",
	"sigsegv",
	"sigkill",
	"out of memory",
	"oom",
	"level=error",
	"\"level\":\"error\"",
	"\"level\":\"fatal\"",
	"[error]",
	" error ",
	"err=",
	"nil pointer",
	"exit status",
	"unhandled rejection",
	"cannot allocate memory",
	"connection refused",
	"context deadline exceeded",
}

var warnKeywords = []string{
	"level=warn",
	"\"level\":\"warn\"",
	"[warn]",
	" warn ",
	"warning:",
	"retrying",
	"deprecated",
	"timeout",
	"slow query",
	"high memory",
}

// ParseLogs splits raw container log output into numbered, level-classified LogLines.
func ParseLogs(raw string) []model.LogLine {
	raw = strings.TrimRight(raw, "\r\n")
	if raw == "" {
		return nil
	}
	rawLines := strings.Split(raw, "\n")
	lines := make([]model.LogLine, 0, len(rawLines))
	for i, line := range rawLines {
		line = strings.TrimRight(line, "\r")
		ts, text := splitLeadingTimestamp(line)
		lines = append(lines, model.LogLine{
			Number:    i + 1,
			Timestamp: ts,
			Text:      text,
			Level:     classifyLogLevel(text),
		})
	}
	return lines
}

func splitLeadingTimestamp(line string) (string, string) {
	spaceIdx := strings.IndexByte(line, ' ')
	if spaceIdx < 19 || spaceIdx > 40 {
		return "", line
	}
	candidate := line[:spaceIdx]
	if t, err := time.Parse(time.RFC3339Nano, candidate); err == nil {
		return t.UTC().Format("15:04:05.000"), line[spaceIdx+1:]
	}
	return "", line
}

func classifyLogLevel(text string) string {
	lower := strings.ToLower(text)
	for _, kw := range errorKeywords {
		if strings.Contains(lower, kw) {
			return "error"
		}
	}
	for _, kw := range warnKeywords {
		if strings.Contains(lower, kw) {
			return "warn"
		}
	}
	return "info"
}
