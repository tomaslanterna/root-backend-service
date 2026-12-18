package postgres

import (
	"strings"
	"testing"
)

type countingScanner struct{ dest int }

func (c *countingScanner) Scan(dest ...interface{}) error {
	c.dest = len(dest)
	return nil
}

// scanTransfer y transferColumns tienen que ir a la par: una columna de más o de menos rompe todas las lecturas.
func TestScanTransferMatchesColumns(t *testing.T) {
	columns := 0
	for _, column := range strings.Split(transferColumns, ",") {
		if strings.TrimSpace(column) != "" {
			columns++
		}
	}
	scanner := &countingScanner{}
	if _, err := scanTransfer(scanner); err != nil {
		t.Fatal(err)
	}
	if scanner.dest != columns {
		t.Fatalf("scanTransfer lee %d valores y transferColumns tiene %d columnas", scanner.dest, columns)
	}
}
