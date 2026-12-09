package services

import (
	"fmt"
	"strconv"
	"strings"
)

var quantitySuffixes = []struct {
	suffix string
	mult   float64
}{
	{"Ki", 1 << 10}, {"Mi", 1 << 20}, {"Gi", 1 << 30}, {"Ti", 1 << 40}, {"Pi", 1 << 50}, {"Ei", 1 << 60},
	{"m", 1e-3}, {"k", 1e3}, {"M", 1e6}, {"G", 1e9}, {"T", 1e12}, {"P", 1e15}, {"E", 1e18},
}

// parseQuantity parses a Kubernetes resource quantity (100m, 0.5, 128Mi, 1G) into base units.
func parseQuantity(v any) (float64, error) {
	switch n := v.(type) {
	case int:
		return float64(n), nil
	case int64:
		return float64(n), nil
	case uint64:
		return float64(n), nil
	case float64:
		return n, nil
	case string:
		s := strings.TrimSpace(n)
		mult := 1.0
		for _, q := range quantitySuffixes {
			if num, ok := strings.CutSuffix(s, q.suffix); ok {
				s, mult = num, q.mult
				break
			}
		}
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || f < 0 {
			return 0, fmt.Errorf("invalid quantity %q", n)
		}
		return f * mult, nil
	default:
		return 0, fmt.Errorf("invalid quantity %v", v)
	}
}
