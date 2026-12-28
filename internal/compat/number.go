// Package compat holds the input rules clients of femme already rely on where Go's standard
// library is stricter or looser: numbers, JSON bodies, query strings and body hashes.
package compat

import (
	"math/big"
	"regexp"
	"strconv"
	"strings"
)

// ParseInt reads a decimal integer of the given size. Unlike strconv it takes underscores between
// digits, as in 1_000.
func ParseInt(s string, bits int) (int64, bool) {
	sign, digits, ok := splitInt(s)
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(sign+digits, 10, bits)
	return n, err == nil
}

// ParseUint is ParseInt for unsigned sizes. "-0" is 0.
func ParseUint(s string, bits int) (uint64, bool) {
	sign, digits, ok := splitInt(s)
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseUint(digits, 10, bits)
	return n, err == nil && (sign == "" || n == 0)
}

func splitInt(s string) (sign, digits string, ok bool) {
	if s != "" && (s[0] == '+' || s[0] == '-') {
		if s[0] == '-' {
			sign = "-"
		}
		s = s[1:]
	}
	if s == "" || s[0] == '_' || s[len(s)-1] == '_' {
		return "", "", false
	}
	for i := range len(s) {
		if s[i] != '_' && (s[i] < '0' || s[i] > '9') {
			return "", "", false
		}
	}
	return sign, strings.ReplaceAll(s, "_", ""), true
}

var (
	decimalFloat = regexp.MustCompile(`^[+-]?(\d(_?\d)*\.?(\d(_?\d)*)?|\.\d(_?\d)*)([eE][+-]?\d(_?\d)*)?$`)
	hexFloat     = regexp.MustCompile(`^[+-]?0[xX]([0-9a-fA-F](_?[0-9a-fA-F])*\.?([0-9a-fA-F](_?[0-9a-fA-F])*)?|\.[0-9a-fA-F](_?[0-9a-fA-F])*)([pP][+-]?\d(_?\d)*)?$`)
)

// maxFloat is the longest text read as a float. big.ParseFloat takes seconds for one that fills a body.
const maxFloat = 1024

// jsonInt reads the text of a JSON number or string as an integer: 5, "5", 5.0 and 5e0 are the same.
func jsonInt(s string, bits int, unsigned bool) (*big.Int, bool) {
	if s == "-0" || !strings.ContainsAny(s, ".eE") {
		if unsigned {
			n, ok := ParseUint(s, bits)
			return new(big.Int).SetUint64(n), ok
		}
		n, ok := ParseInt(s, bits)
		return big.NewInt(n), ok
	}
	if len(s) > maxFloat {
		return nil, false
	}
	base := 10
	if hexFloat.MatchString(s) {
		base = 0
	} else if !decimalFloat.MatchString(s) {
		return nil, false
	}
	// The precision of a quadruple float, which decides what still counts as whole.
	f, _, err := big.ParseFloat(strings.ReplaceAll(s, "_", ""), base, 113, big.ToNearestEven)
	if err != nil || f.IsInf() {
		return nil, false
	}
	if f.Sign() == 0 || f.MantExp(nil) < -16494 {
		return new(big.Int), true
	}
	if !f.IsInt() || f.MantExp(nil) > 64 {
		return nil, false
	}
	n, _ := f.Int(nil)
	if unsigned {
		return n, n.Sign() >= 0 && n.BitLen() <= bits
	}
	least := new(big.Int).Neg(new(big.Int).Lsh(big.NewInt(1), uint(bits-1)))
	return n, n.Cmp(least) >= 0 && (n.Sign() < 0 || n.BitLen() < bits)
}
