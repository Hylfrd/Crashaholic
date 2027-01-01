// Package dbschema contains additive SQLite migrations for existing databases.
package dbschema

import "database/sql"

type Column struct {
	Name       string
	Definition string
}

// EnsureColumns takes only schema constants, never user-provided identifiers
// or SQL. Read all column names before ALTER: a project has one DB connection.
func EnsureColumns(db *sql.DB, table string, columns ...Column) error {
	rows, err := db.Query("SELECT name FROM pragma_table_info(?)", table)
	if err != nil {
		return err
	}
	defer rows.Close()
	existing := make(map[string]bool)
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		existing[name] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, col := range columns {
		if existing[col.Name] {
			continue
		}
		if _, err := db.Exec("ALTER TABLE " + table + " ADD COLUMN " + col.Name + " " + col.Definition); err != nil {
			return err
		}
		existing[col.Name] = true
	}
	return nil
}
