// Command browser-mcp lets Claude use a signed-in Chrome that its owner can take over.
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "usage: browser-mcp <command>")
	os.Exit(2)
}
