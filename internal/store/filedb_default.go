//go:build !rmfiledb

package store

// FileDBHarness 在普通构建里恒为假（见 filedb_testmode.go）。
const FileDBHarness = false
