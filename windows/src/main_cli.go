//go:build !windows || cli

package main

import "os"

func main() {
	os.Exit(realMain())
}
