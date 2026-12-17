package composio

import (
	"context"
	"net/http"
	"strings"
)

func (c *Client) notionTableMarkdown(ctx context.Context, connectedAccountID, blockID string, depth int, hasHeader bool) (string, error) {
	if depth > 3 {
		return "", nil
	}
	var rows [][]string
	width := 0
	cursor := ""
	for page := 0; page < 5; page++ {
		parameters := []proxyParameter{{Name: "page_size", Value: "50", Type: "query"}}
		if cursor != "" {
			parameters = append(parameters, proxyParameter{Name: "start_cursor", Value: cursor, Type: "query"})
		}
		var wire struct {
			Results []struct {
				Type     string `json:"type"`
				TableRow struct {
					Cells [][]struct {
						PlainText string `json:"plain_text"`
					} `json:"cells"`
				} `json:"table_row"`
			} `json:"results"`
			NextCursor string `json:"next_cursor"`
			HasMore    bool   `json:"has_more"`
		}
		if err := c.notionProxy(ctx, connectedAccountID, "/v1/blocks/"+blockID+"/children", http.MethodGet, parameters, nil, &wire, "read Notion table"); err != nil {
			return "", err
		}
		for _, block := range wire.Results {
			if block.Type != "table_row" {
				continue
			}
			row := make([]string, 0, len(block.TableRow.Cells))
			for _, cell := range block.TableRow.Cells {
				row = append(row, notionTableCell(joinPlainText(cell)))
			}
			width = max(width, len(row))
			rows = append(rows, row)
		}
		if !wire.HasMore || strings.TrimSpace(wire.NextCursor) == "" || wire.NextCursor == cursor {
			break
		}
		cursor = wire.NextCursor
	}
	if width == 0 {
		return "", nil
	}
	var builder strings.Builder
	writeRow := func(cells []string) {
		builder.WriteString("|")
		for column := 0; column < width; column++ {
			builder.WriteString(" ")
			if column < len(cells) {
				builder.WriteString(cells[column])
			}
			builder.WriteString(" |")
		}
		builder.WriteString("\n")
	}
	builder.WriteString("\n")
	if hasHeader {
		writeRow(rows[0])
		rows = rows[1:]
	} else {
		writeRow(nil)
	}
	separator := make([]string, width)
	for column := range separator {
		separator[column] = "---"
	}
	writeRow(separator)
	for _, row := range rows {
		writeRow(row)
	}
	builder.WriteString("\n")
	return builder.String(), nil
}

var notionTableCellReplacer = strings.NewReplacer("\\", "\\\\", "|", "\\|", "\r", "<br>", "\n", "<br>")

func notionTableCell(value string) string {
	value = strings.ReplaceAll(value, "\r\n", "\n")
	return notionTableCellReplacer.Replace(value)
}
