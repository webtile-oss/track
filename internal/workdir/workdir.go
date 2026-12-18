// Package workdir resolves the working directory of a child process. Windows cannot start a program whose working
// directory is 248 characters or longer, even though Go's own file APIs handle long paths. Other systems have no such
// limit.
package workdir

import (
	"fmt"

	"github.com/webtile-oss/track/internal/terr"
)

// maxWorkingDirUnits is the first length, in UTF-16 code units, that Windows refuses as a working directory.
const maxWorkingDirUnits = 248

// tooLongError returns the error for a working directory dir of units UTF-16 code units that Windows cannot start
// program in. It is an INVALID_REQUEST error, because the fix is a shorter workspace path, so the daemon, the MCP tools
// and the CLI pass its message to the caller instead of replacing it with "internal error".
func tooLongError(program, dir string, units int) error {
	return terr.New(terr.CodeInvalidRequest, fmt.Sprintf("cannot start %s in %s: the path is %d characters and Windows cannot start a program in a folder longer than %d characters; move the workspace to a shorter path (for example with subst)", program, dir, units, maxWorkingDirUnits-1))
}
