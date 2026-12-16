// Command oldhelper behaves like an sbx-exec from before framed uploads: it treats the upload
// commands the way every helper treats a command that it does not know.
package main

import (
	"os"

	"github.com/brendatamaar/arcana/internal/sbxexec"
)

func main() {
	args := os.Args[1:]
	if len(args) > 0 && (args[0] == "put" || args[0] == "unpack") {
		args[0] = "unknown"
	}
	os.Exit(sbxexec.Main(args, os.Stderr))
}
