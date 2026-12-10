//go:build ncruces

package main

import (
	"github.com/ncruces/go-sqlite3"
	_ "github.com/ncruces/go-sqlite3/driver"
	"github.com/ncruces/go-sqlite3/ext/fts5"
)

func init() {
	engineName = "github.com/ncruces/go-sqlite3"
	driverName = "sqlite3"
	// In v0.39.0 FTS5 is an opt-in extension, not part of the default build.
	sqlite3.AutoExtension(fts5.Register)
	newStore = func() Store { return &sqlStore{} }
	storeInfo = sqlInfo
}
