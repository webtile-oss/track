//go:build tools

// Package tools pins shared module dependencies across parallel development lanes.
package tools

import (
	_ "github.com/maruel/panicparse/v2/stack"
	_ "github.com/modelcontextprotocol/go-sdk/mcp"
	_ "golang.org/x/sys/unix"
	_ "modernc.org/libc"
	_ "modernc.org/sqlite"
)
