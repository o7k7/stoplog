// Command stoplog is the open-source build of Stoplog. The program itself
// is package cli; this is the build with nothing added to it.
package main

import "github.com/o7k7/stoplog/cli"

// version is set by release builds with -ldflags "-X main.version=v0.1.0".
// A build made with "go install …@v0.1.0" has no ldflags, and cli then
// takes the module version the Go toolchain records.
var version = ""

func main() {
	cli.Run(cli.Build{Version: version})
}
