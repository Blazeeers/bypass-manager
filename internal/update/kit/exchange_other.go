//go:build !linux || !amd64

package kit

func exchangeDirs(a, b string) (bool, error) { return false, nil }
