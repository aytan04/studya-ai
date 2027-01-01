// Package migrations holds the SQL migrations of the database inside the
// binary: cmd/migrate runs them from FS, so the Docker image needs neither
// the .sql files nor the goose tool. sqlc reads the same files for the
// schema (sqlc.yaml); it reads only the .sql files of this folder.
package migrations

import "embed"

// FS holds every .sql file of this folder, at its root
// (00001_create_users.sql, ...). It is an fs.FS, which goose reads.
//
//go:embed *.sql
var FS embed.FS
