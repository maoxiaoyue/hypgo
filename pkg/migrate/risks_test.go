package migrate

import (
	"strings"
	"testing"
)

// TestRisksIgnoresUniqueOnNewNullableColumn：UNIQUE 含同一次新增的可空、無 DEFAULT 欄位時不算有風險
// （既有資料列在那一欄全是 NULL）。先前在既有的 model 加一個 bun:",unique" 欄位就要 --allow-risky
func TestRisksIgnoresUniqueOnNewNullableColumn(t *testing.T) {
	add := func(col ColumnSchema) Change { c := col; return Change{Type: AddColumn, Table: "t", Column: &c} }
	uniq := func(cols ...string) Change {
		return Change{Type: AddUnique, Table: "t", Unique: &UniqueSchema{Columns: cols}}
	}
	cases := []struct {
		name    string
		changes []Change
		risky   int
	}{
		{"new nullable column", []Change{add(ColumnSchema{Name: "sku", SQLType: "VARCHAR"}), uniq("sku")}, 0},
		{"existing column", []Change{uniq("code")}, 1},
		{"new NOT NULL column with a default", []Change{add(ColumnSchema{Name: "sku", SQLType: "VARCHAR", NotNull: true, Default: "''"}), uniq("sku")}, 1},
		{"new NOT NULL column without a default", []Change{add(ColumnSchema{Name: "sku", SQLType: "VARCHAR", NotNull: true}), uniq("sku")}, 1},
		{"new nullable column with a default", []Change{add(ColumnSchema{Name: "sku", SQLType: "VARCHAR", Default: "'x'"}), uniq("sku")}, 1},
		{"composite with one new nullable column", []Change{add(ColumnSchema{Name: "sku", SQLType: "VARCHAR"}), uniq("code", "sku")}, 0},
		{"same column name in another table", []Change{{Type: AddColumn, Table: "other", Column: &ColumnSchema{Name: "sku"}}, uniq("sku")}, 1},
	}
	for _, tc := range cases {
		if got := Risks(tc.changes); len(got) != tc.risky {
			t.Errorf("%s: Risks = %v, want %d", tc.name, got, tc.risky)
		}
	}

	// SET NOT NULL 照舊
	old, cur := ColumnSchema{Name: "code"}, ColumnSchema{Name: "code", NotNull: true}
	got := Risks([]Change{{Type: AlterColumn, Table: "t", Column: &cur, OldCol: &old}})
	if len(got) != 1 || !strings.Contains(got[0], "NOT NULL") {
		t.Errorf("SET NOT NULL: %v", got)
	}
}

func TestNormalizeDialectAcceptsTiDB(t *testing.T) {
	if d, err := NormalizeDialect("TiDB"); err != nil || d != DialectMySQL {
		t.Errorf("NormalizeDialect(TiDB) = %q, %v", d, err)
	}
}
