package bank

import (
	"encoding/csv"
	"encoding/json"
	"io"
)

func writeJSON(out io.Writer, v any) error {
	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func writeCSV(out io.Writer, header []string, rows [][]string) error {
	w := csv.NewWriter(out)
	if len(header) > 0 {
		_ = w.Write(header)
	}
	for _, row := range rows {
		_ = w.Write(row)
	}
	w.Flush()
	return w.Error()
}
