package smtp

import (
	"strings"
	"testing"
)

func TestBuildRFC822LongCyrillicLines(t *testing.T) {
	long := "x" + strings.Repeat("я", 2000)
	for name, m := range map[string]Message{
		"html only":     {From: "a@example.com", To: []string{"b@example.com"}, Subject: "Тест", HTML: long},
		"text and html": {From: "a@example.com", To: []string{"b@example.com"}, Subject: "Тест", HTML: long, Text: long},
	} {
		t.Run(name, func(t *testing.T) {
			for _, line := range strings.Split(string(buildRFC822(m)), "\r\n") {
				if len(line) > 998 {
					t.Errorf("line of %d bytes", len(line))
				}
			}
		})
	}
}
