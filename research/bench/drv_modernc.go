//go:build modernc

package main

import _ "modernc.org/sqlite"

func init() {
	engineName = "modernc.org/sqlite"
	driverName = "sqlite"
	newStore = func() Store { return &sqlStore{} }
	storeInfo = sqlInfo
}
