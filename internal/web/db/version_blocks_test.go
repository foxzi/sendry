package db

import (
	"path/filepath"
	"testing"
)

// A database from before versions kept the blocks: the current version of a
// builder template gets them, older versions and plain HTML do not.
func TestMigrateFillsVersionBlocks(t *testing.T) {
	d, err := New(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.Migrate(); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{
		"ALTER TABLE template_versions DROP COLUMN sections",
		"ALTER TABLE template_versions DROP COLUMN container",
		`INSERT INTO templates (id, name, subject, current_version, sections, container_width, container_transparent) VALUES ('b', 'b', 's', 2, '[{"html":"x"}]', 640, 1), ('p', 'p', 's', 1, '', 600, 0)`,
		`INSERT INTO template_versions (template_id, version, subject) VALUES ('b', 1, 's'), ('b', 2, 's'), ('p', 1, 's')`,
	} {
		if _, err := d.Exec(q); err != nil {
			t.Fatalf("%s: %v", q, err)
		}
	}
	for range 2 { // the second start changes nothing
		if err := d.Migrate(); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		id        string
		version   int
		sections  string
		container bool
	}{{"b", 1, "", false}, {"b", 2, `[{"html":"x"}]`, true}, {"p", 1, "", false}} {
		var sections, container string
		if err := d.QueryRow("SELECT sections, container FROM template_versions WHERE template_id = ? AND version = ?", c.id, c.version).Scan(&sections, &container); err != nil {
			t.Fatal(err)
		}
		if sections != c.sections || (container != "") != c.container {
			t.Errorf("%s v%d: %q %q", c.id, c.version, sections, container)
		}
		if c.container && container != `{"width":640,"radius":8,"radius_top":0,"radius_bottom":0,"padding_v":20,"padding_h":0,"transparent":true,"page_background":""}` {
			t.Errorf("container: %s", container)
		}
	}
}
