// Command webtile-track is the standalone CLI, local daemon, and MCP server for Webtile Track.
package main

import (
	"fmt"
	"os"

	"github.com/webtile-oss/track/internal/brand"
	"github.com/webtile-oss/track/internal/version"
)

func main() {
	fmt.Printf("%s %s\n", brand.BinaryName, version.Current().String())
	os.Exit(0)
}
