package template

import (
	"errors"
	"fmt"
	"regexp"
)

// MaxRenderOutput caps the size of one rendered part (subject, HTML, text).
const MaxRenderOutput = 2 << 20

// ErrOutputTooLarge is returned when a render produces more than MaxRenderOutput.
var ErrOutputTooLarge = errors.New("rendered output is too large")

// limitedBuffer is a bytes buffer that refuses to grow past MaxRenderOutput,
// which stops a runaway {{range}} instead of exhausting memory.
type limitedBuffer struct{ b []byte }

func (l *limitedBuffer) Write(p []byte) (int, error) {
	if len(l.b)+len(p) > MaxRenderOutput {
		return 0, ErrOutputTooLarge
	}
	l.b = append(l.b, p...)
	return len(p), nil
}

func (l *limitedBuffer) String() string { return string(l.b) }

// Limits for content that comes from outside the panel UI (MCP).
const (
	// MaxAnalyzeBytes is the total size of the template parts the sample
	// data builder is run on.
	MaxAnalyzeBytes = 256 << 10
	// MaxBlockDepth is the deepest nesting of if/range/with actions.
	MaxBlockDepth = 20
	// MaxRangeDepth is the deepest nesting of range actions.
	MaxRangeDepth = 3
)

var (
	actionKindRE = regexp.MustCompile(`\{\{-?\s*(range|if|with|block|define|template|end)\b([^}]*)\}\}`)
	rangeIntRE   = regexp.MustCompile(`^\s*(?:\$[A-Za-z_]\w*\s*(?:,\s*\$[A-Za-z_]\w*\s*)?:?=\s*)?[-+(\s]*\d`)
)

// CheckComplexity rejects template source that can make a render run away:
// define/template/block (recursion), range over a number, deep nesting.
// It is linear in the size of src.
func CheckComplexity(src string) error {
	var stack []bool // true for range
	ranges := 0
	for _, m := range actionKindRE.FindAllStringSubmatch(src, -1) {
		switch m[1] {
		case "define", "template", "block":
			return fmt.Errorf("{{%s}} is not allowed in templates written through MCP", m[1])
		case "end":
			if n := len(stack); n > 0 {
				if stack[n-1] {
					ranges--
				}
				stack = stack[:n-1]
			}
		default:
			isRange := m[1] == "range"
			if isRange && rangeIntRE.MatchString(m[2]) {
				return errors.New("{{range}} over a number is not allowed")
			}
			stack = append(stack, isRange)
			if isRange {
				ranges++
			}
			if len(stack) > MaxBlockDepth {
				return fmt.Errorf("templates nest {{if}}/{{range}}/{{with}} deeper than %d levels", MaxBlockDepth)
			}
			if ranges > MaxRangeDepth {
				return fmt.Errorf("{{range}} nested deeper than %d levels", MaxRangeDepth)
			}
		}
	}
	return nil
}

// Analyzable reports whether the parts are small and simple enough to build
// sample data from (that is quadratic or worse on hostile input).
func Analyzable(parts ...string) error {
	total := 0
	for _, p := range parts {
		total += len(p)
		if err := CheckComplexity(p); err != nil {
			return err
		}
	}
	if total > MaxAnalyzeBytes {
		return fmt.Errorf("template parts are larger than %d KB", MaxAnalyzeBytes>>10)
	}
	return nil
}
