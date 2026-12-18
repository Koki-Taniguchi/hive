package mention

import (
	"bufio"
	"context"
	"io"
	"strings"
)

// SelectText keeps terminators exactly as read. A long unselected line
// takes a fixed amount of memory. The last line need not end with LF.
func SelectText(ctx context.Context, r io.Reader, at Location) (string, error) {
	if err := at.Validate(); err != nil {
		return "", err
	}
	var selected strings.Builder
	reader := bufio.NewReader(r)
	line := 1
	partial := false
	for {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		part, err := reader.ReadSlice('\n')
		if line >= at.First {
			if len(part) > MaxBytes-selected.Len() {
				return "", ErrSize
			}
			selected.Write(part)
		}
		switch err {
		case bufio.ErrBufferFull:
			partial = true
		case io.EOF:
			if at.Last == 0 || line == at.Last && (len(part) > 0 || partial) {
				return selected.String(), nil
			}
			return "", ErrLines
		case nil:
			if line == at.Last {
				return selected.String(), nil
			}
			line++
			partial = false
		default:
			return "", err
		}
	}
}
