package manifest

import (
	"fmt"
	"math"
	"regexp"
	"strconv"
)

// When is a parsed step condition (D10): "<step_id>.<field> <op> <number>".
// The engine reads Field, a top-level number, from Step's out/output.json and
// runs the step only when Holds is true. Nothing else is accepted: no logic
// operators, no strings, no nesting.
type When struct {
	Step  string
	Field string
	Op    string // > >= == != < <=
	Value float64
}

var whenRE = regexp.MustCompile(`^\s*([a-z0-9][a-z0-9_-]{0,62})\.([A-Za-z_][A-Za-z0-9_]*)\s*(>=|<=|==|!=|>|<)\s*(-?[0-9]{1,15}(?:\.[0-9]{1,15})?)\s*$`)

// ParseWhen reads one `when` string. The error says what the grammar is.
func ParseWhen(s string) (When, error) {
	m := whenRE.FindStringSubmatch(s)
	if m == nil {
		return When{}, fmt.Errorf("%q is not of the form <step>.<field> <op> <number>, with op one of > >= == != < <=", s)
	}
	v, err := strconv.ParseFloat(m[4], 64)
	if err != nil || math.IsInf(v, 0) || math.IsNaN(v) {
		return When{}, fmt.Errorf("%q: %q is not a usable number", s, m[4])
	}
	return When{Step: m[1], Field: m[2], Op: m[3], Value: v}, nil
}

// Holds reports whether v satisfies the condition.
func (w When) Holds(v float64) bool {
	switch w.Op {
	case ">":
		return v > w.Value
	case ">=":
		return v >= w.Value
	case "==":
		return v == w.Value
	case "!=":
		return v != w.Value
	case "<":
		return v < w.Value
	case "<=":
		return v <= w.Value
	}
	return false
}
