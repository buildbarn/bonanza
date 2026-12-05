package render

import (
	"fmt"
	"strconv"
	"strings"

	"bonanza.build/pkg/encoding/utf8stat"
)

// renderBytes renders the value of a bytes field. If the value is
// UTF-8 encoded text, it is rendered as a table containing its lines,
// prefixed with line numbers. Otherwise, it is rendered as a hex dump.
// As the value may be a chunk of a larger file, it may start and end
// in the middle of a rune.
func renderBytes(data []byte) Doc {
	if len(data) == 0 {
		return jsonValue("")
	}
	if utf8stat.Compute(data).IsValidPartialFile() {
		return renderTextLines(data)
	}
	return renderHexDump(data)
}

// renderTextLines renders text as a table containing its lines,
// prefixed with line numbers. Partial runes at the start and end of
// the text are displayed as U+FFFD. Carriage returns preceding
// newlines are removed.
func renderTextLines(data []byte) Doc {
	lines := strings.SplitAfter(strings.ToValidUTF8(string(data), "�"), "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	rows := make([][]Doc, 0, len(lines))
	for i, line := range lines {
		if strings.HasSuffix(line, "\n") {
			line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		}
		rows = append(rows, []Doc{
			Styled(RoleDim, strconv.Itoa(i+1)),
			Text(line),
		})
	}
	return CompactTable(
		[]TableColumn{
			{Name: "Line", AlignRight: true},
			{Name: "Text"},
		},
		rows,
	)
}

const hexDumpBytesPerRow = 16

// renderHexDump renders binary data as a table resembling the output
// of "hexdump -C", containing the offset, the hexadecimal value, and
// the printable characters of every 16 bytes.
func renderHexDump(data []byte) Doc {
	const hexDigits = "0123456789abcdef"
	rows := make([][]Doc, 0, (len(data)+hexDumpBytesPerRow-1)/hexDumpBytesPerRow)
	for offset := 0; offset < len(data); offset += hexDumpBytesPerRow {
		row := data[offset:min(offset+hexDumpBytesPerRow, len(data))]
		var hexValues, characters strings.Builder
		for i := range hexDumpBytesPerRow {
			if i > 0 {
				hexValues.WriteByte(' ')
				if i == hexDumpBytesPerRow/2 {
					hexValues.WriteByte(' ')
				}
			}
			if i < len(row) {
				b := row[i]
				hexValues.WriteByte(hexDigits[b>>4])
				hexValues.WriteByte(hexDigits[b&0xf])
				if b >= 0x20 && b < 0x7f {
					characters.WriteByte(b)
				} else {
					characters.WriteByte('.')
				}
			} else {
				// Pad the last row, so that the
				// characters remain aligned when the
				// table is displayed without padding.
				hexValues.WriteString("  ")
			}
		}
		rows = append(rows, []Doc{
			Styled(RoleDim, fmt.Sprintf("%08x", offset)),
			Styled(RoleLiteral, hexValues.String()),
			Text(characters.String()),
		})
	}
	return CompactTable(
		[]TableColumn{
			{Name: "Offset", AlignRight: true},
			{Name: "Hex"},
			{Name: "Characters"},
		},
		rows,
	)
}
