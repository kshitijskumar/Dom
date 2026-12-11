package platform

import (
	"path/filepath"
	"strconv"
	"strings"
)

func compareNodeVersionDir(a, b string) int {
	va := parseSemver(filepath.Base(filepath.Dir(a)))
	vb := parseSemver(filepath.Base(filepath.Dir(b)))
	for i := range va {
		if va[i] != vb[i] {
			if va[i] < vb[i] {
				return -1
			}
			return 1
		}
	}
	return strings.Compare(a, b)
}

func parseSemver(s string) [3]int {
	s = strings.TrimPrefix(s, "v")
	var out [3]int
	parts := strings.SplitN(s, ".", 3)
	for i := 0; i < len(parts) && i < 3; i++ {
		p := parts[i]
		if idx := strings.IndexAny(p, "-+"); idx >= 0 {
			p = p[:idx]
		}
		out[i], _ = strconv.Atoi(p)
	}
	return out
}
