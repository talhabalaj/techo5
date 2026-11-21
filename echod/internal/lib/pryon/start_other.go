//go:build !dot || !linux

package pryon

import "errors"

// Available is false: only the Echo Dot 2nd gen's image looks for Fire OS's engine.
func Available() bool { return false }

// Start fails: see Available.
func Start() (*Process, error) { return nil, errors.New("pryon: only on the Echo Dot 2nd gen") }
