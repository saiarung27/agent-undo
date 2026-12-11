//go:build !linux && !darwin

package clone

import "errors"

func cloneFile(src, dst string) error { return errors.New("clone not supported") }
