package computeruse_test

import (
	"encoding/csv"
	"os"
	"strings"
	"testing"
)

func TestComputerUseSurvey(t *testing.T) {
	f, err := os.Open("projects.csv")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil || len(rows) != 101 || len(rows[0]) != 6 {
		t.Fatal(len(rows), err)
	}
	seen := map[string]bool{}
	for _, row := range rows[1:] {
		key := strings.ToLower(row[1])
		if seen[key] || strings.Count(key, "/") != 1 || row[3] == "" || row[3] == "NOASSERTION" || row[4] == "" || row[5] != "https://github.com/"+row[1] {
			t.Fatal(row)
		}
		seen[key] = true
	}
}
