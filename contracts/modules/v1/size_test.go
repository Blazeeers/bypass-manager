package modules

import (
	"math"
	"strings"
	"testing"
)

func TestFileSizeOverflow(t *testing.T) {
	digest := strings.Repeat("a", 64)
	if validFiles([]FileEntry{{Path: "a", SHA256: digest, Size: 1}, {Path: "b", SHA256: digest, Size: math.MaxInt64}}) == nil {
		t.Fatal("overflow accepted")
	}
}
