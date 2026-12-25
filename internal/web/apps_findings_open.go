package web

import "io"

// OpenFindings counts the open findings of a report.json, as an app's card shows
// them, for a place that may tell the number and no word of the report.
func OpenFindings(r io.Reader) (int, error) {
	list, err := parseFindingsStream(r)
	if err != nil {
		return 0, err
	}
	return openFindingCount(list), nil
}
