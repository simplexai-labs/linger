//go:build !unix

package main

func absorbDesktopSIGPIPE() func() {
	return func() {}
}
