package extract

import (
	"context"
	"encoding/csv"
	"errors"
	"io"
	"strings"
)

func csvReader(text string, f Format) *csv.Reader {
	r := csv.NewReader(strings.NewReader(text))
	if f == TSV {
		r.Comma = '\t'
	}
	r.FieldsPerRecord = -1
	r.LazyQuotes = true
	r.ReuseRecord = true
	return r
}

func csvFirstRecord(text string, f Format) bool {
	_, err := csvReader(text, f).Read()
	return err == nil
}

// parseCSV reads CSV or TSV with encoding/csv: one segment per row, its
// non-empty cells joined with " / ". The header row is kept as segment 1.
func parseCSV(ctx context.Context, text string, f Format) ([]Segment, error) {
	chk := ticker(ctx)
	r := csvReader(text, f)
	var out []Segment
	for {
		if err := chk(); err != nil {
			return nil, err
		}
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, unreadable("The %s file could not be read: row %d is malformed.", strings.ToUpper(string(f)), len(out)+1)
		}
		var cells []string
		for _, c := range rec {
			if c = strings.TrimSpace(c); c != "" {
				cells = append(cells, c)
			}
		}
		if len(cells) > 0 {
			out = append(out, Segment{Text: strings.Join(cells, " / ")})
		}
	}
}
