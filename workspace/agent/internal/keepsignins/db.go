package keepsignins

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"slices"
	"strings"

	_ "modernc.org/sqlite" // pure-Go SQLite driver (registers "sqlite")

	"github.com/k-k1/agent-fleet/workspace/agent/internal/fstore"
)

// Every database is read and written through SQLite in this process's memory and moved to or
// from the keep volume as bytes: SQLite's locks do not hold over NFS, and a temporary file would
// leave the tokens behind when the start is killed.

// image is the driver connection's access to a database as bytes.
type image interface {
	Serialize() ([]byte, error)
	Deserialize([]byte) error
}

// inMemory runs f on an empty in-memory database. One connection, because an in-memory database
// belongs to the connection that opened it.
func inMemory(f func(ctx context.Context, c *sql.Conn) error) error {
	db, err := sql.Open("sqlite", "file::memory:")
	if err != nil {
		return err
	}
	defer db.Close()
	ctx := context.Background()
	c, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer c.Close()
	return f(ctx, c)
}

// attach opens the database file at path beside the in-memory one.
func attach(ctx context.Context, c *sql.Conn, path, name, mode string) error {
	u := url.URL{Scheme: "file", Path: path, RawQuery: "mode=" + mode}
	if _, err := c.ExecContext(ctx, `PRAGMA busy_timeout = 3000`); err != nil {
		return err
	}
	_, err := c.ExecContext(ctx, `ATTACH DATABASE ? AS `+quote(name), u.String())
	return err
}

func quote(name string) string { return `"` + strings.ReplaceAll(name, `"`, `""`) + `"` }

func exists(path string) (bool, error) {
	fi, err := os.Stat(path)
	if missing(err) {
		return false, nil
	}
	if err == nil && !fi.Mode().IsRegular() {
		return false, fmt.Errorf("%s is not a file", path)
	}
	return err == nil, err
}

func strs(ctx context.Context, c *sql.Conn, query string, args ...any) ([]string, error) {
	rows, err := c.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// columns are the columns of a table that can be written, none when there is no such table.
func columns(ctx context.Context, c *sql.Conn, schema, table string) ([]string, error) {
	return strs(ctx, c, `SELECT name FROM pragma_table_xinfo(?, ?) WHERE hidden = 0`, table, schema)
}

// loginRows counts the rows of the login tables. A table this version of the CLI does not have
// counts as empty.
func (d *database) loginRows(ctx context.Context, c *sql.Conn, schema string) (n int, err error) {
	for _, t := range d.login {
		cols, err := columns(ctx, c, schema, t)
		if err != nil {
			return 0, err
		}
		if len(cols) == 0 {
			continue
		}
		var rows int
		if err := c.QueryRowContext(ctx, `SELECT count(*) FROM `+quote(schema)+`.`+quote(t)).Scan(&rows); err != nil {
			return 0, err
		}
		n += rows
	}
	return n, nil
}

func (d *database) signedIn(path string) (in bool, err error) {
	if ok, err := exists(path); !ok {
		return false, err
	}
	err = inMemory(func(ctx context.Context, c *sql.Conn) error {
		if err := attach(ctx, c, path, "home", "ro"); err != nil {
			return err
		}
		n, err := d.loginRows(ctx, c, "home")
		in = n > 0
		return err
	})
	return in, err
}

// extract is the login of the database at path as a database of its own, nil when there is no
// login in it.
func (d *database) extract(path string) (b []byte, err error) {
	if ok, err := exists(path); !ok {
		return nil, err
	}
	err = inMemory(func(ctx context.Context, c *sql.Conn) error {
		if err := attach(ctx, c, path, "home", "ro"); err != nil {
			return err
		}
		// One read transaction, so the schema and the rows are of the same moment.
		if _, err := c.ExecContext(ctx, `BEGIN`); err != nil {
			return err
		}
		if n, err := d.loginRows(ctx, c, "home"); err != nil || n == 0 {
			return err
		}
		if err := d.copySchema(ctx, c, "table"); err != nil {
			return err
		}
		for _, t := range slices.Concat(d.login, d.extra, []string{d.migrations}) {
			if _, err := copyRows(ctx, c, "home", "main", t); err != nil {
				return err
			}
		}
		// After the rows, which a trigger would act on.
		if err := d.copySchema(ctx, c, "index", "view", "trigger"); err != nil {
			return err
		}
		for _, p := range []string{"user_version", "application_id"} {
			var v int64
			if err := c.QueryRowContext(ctx, `PRAGMA home.`+p).Scan(&v); err != nil {
				return err
			}
			if _, err := c.ExecContext(ctx, fmt.Sprintf(`PRAGMA main.%s = %d`, p, v)); err != nil {
				return err
			}
		}
		if _, err := c.ExecContext(ctx, `COMMIT`); err != nil {
			return err
		}
		return c.Raw(func(dc any) error {
			b, err = dc.(image).Serialize()
			return err
		})
	})
	return b, err
}

// copySchema creates home's objects of these types in main. SQLite's own tables and the ones
// behind a virtual table are made by the statements that need them.
func (d *database) copySchema(ctx context.Context, c *sql.Conn, types ...string) error {
	for _, typ := range types {
		stmts, err := strs(ctx, c, `SELECT sql FROM home.sqlite_master WHERE type = ? AND sql IS NOT NULL
			AND name NOT LIKE 'sqlite\_%' ESCAPE '\'
			AND name NOT IN (SELECT name FROM pragma_table_list WHERE schema = 'home' AND type = 'shadow')
			ORDER BY rowid`, typ)
		if err != nil {
			return err
		}
		for _, s := range stmts {
			if _, err := c.ExecContext(ctx, s); err != nil {
				return err
			}
		}
	}
	return nil
}

// copyRows copies the columns both sides have, and reports whether both have the table at all.
func copyRows(ctx context.Context, c *sql.Conn, from, to, table string) (bool, error) {
	src, err := columns(ctx, c, from, table)
	if err != nil {
		return false, err
	}
	dst, err := columns(ctx, c, to, table)
	if err != nil {
		return false, err
	}
	var both []string
	for _, n := range src {
		if slices.Contains(dst, n) {
			both = append(both, quote(n))
		}
	}
	if len(both) == 0 {
		return false, nil
	}
	cols := strings.Join(both, ", ")
	_, err = c.ExecContext(ctx, fmt.Sprintf(`INSERT OR REPLACE INTO %s.%s (%s) SELECT %s FROM %s.%s`,
		quote(to), quote(table), cols, cols, quote(from), quote(table)))
	return true, err
}

// restore puts the copy at src into the home's database at dst, which holds no login, and
// reports whether there was a copy. With no database there the copy becomes it; one that exists
// (a CLI of the golden snapshot made it) gets the rows alone.
func (d *database) restore(src, dst string) (bool, error) {
	b, err := os.ReadFile(src)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	there, err := exists(dst)
	if err != nil {
		return false, err
	}
	if !there {
		// Left over from a database that is gone, they would be read as part of the new one.
		for _, side := range []string{"-wal", "-shm", "-journal"} {
			if err := removeFile(dst + side); err != nil {
				return false, err
			}
		}
		return true, fstore.WriteFileAtomic(dst, b, 0o600)
	}
	err = inMemory(func(ctx context.Context, c *sql.Conn) error {
		if err := c.Raw(func(dc any) error { return dc.(image).Deserialize(b) }); err != nil {
			return err
		}
		if err := attach(ctx, c, dst, "home", "rw"); err != nil {
			return err
		}
		if _, err := c.ExecContext(ctx, `BEGIN IMMEDIATE`); err != nil {
			return err
		}
		for _, t := range d.login {
			var n int
			cols, err := columns(ctx, c, "main", t)
			if err != nil {
				return err
			}
			if len(cols) == 0 {
				continue
			}
			if err := c.QueryRowContext(ctx, `SELECT count(*) FROM main.`+quote(t)).Scan(&n); err != nil {
				return err
			}
			if n == 0 {
				continue
			}
			if ok, err := copyRows(ctx, c, "main", "home", t); err != nil {
				return err
			} else if !ok {
				return fmt.Errorf("this version of the CLI has no table %s", t)
			}
		}
		for _, t := range d.extra {
			if _, err := copyRows(ctx, c, "main", "home", t); err != nil {
				return err
			}
		}
		_, err := c.ExecContext(ctx, `COMMIT`)
		return err
	})
	return err == nil, err
}
