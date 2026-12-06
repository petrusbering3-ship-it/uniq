// uniq-core: the brain behind the Uniq app (console build). See internal/cli.
package main

import (
	"fmt"
	"os"

	"uniq/internal/cli"
)

func main() {
	if err := cli.Main(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "uniq-core:", err)
		os.Exit(1)
	}
}
