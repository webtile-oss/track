// Package workdir resolves the working directory of a child process. Windows cannot start a program whose working
// directory is 248 characters or longer, even though Go's own file APIs handle long paths. Other systems have no such
// limit.
package workdir
