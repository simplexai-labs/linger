# Notion simple tables

Page imports render Notion `table` blocks as Markdown tables. Table rows are
read in source order across child pages, preserving empty cells, adjacent
rich-text runs, literal pipes, and line breaks within a cell. A column header
uses the table's first row; a table without column headers receives an empty
Markdown header so its first data row remains data.

Table traversal follows the page import's existing limits: at most five child
pages of 50 rows and a maximum child depth of three. Table block and row shapes
are documented in the
[Notion block reference](https://developers.notion.com/reference/block#table).
