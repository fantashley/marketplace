//go:build !unix

package main

import "errors"

func lockPath(string) (func(), error) {
	return nil, errors.New("the admin socket needs a Unix system")
}
