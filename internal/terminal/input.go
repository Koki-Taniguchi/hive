package terminal

import (
	"context"
	"errors"
	"io"
	"unicode/utf8"

	"github.com/Koki-Taniguchi/hive/internal/lineinput"
)

// lineReader is shared by the prompt, picker, questions and approvals. A
// cancelled interaction must never contribute input to a later interaction.
type lineReader interface {
	ReadLine(context.Context) (string, error)
}

func content(in io.Reader, value string) (string, error) {
	if value != "-" {
		return value, nil
	}
	const max = lineinput.MaxBytes
	data, err := io.ReadAll(io.LimitReader(in, max+1))
	if err != nil {
		return "", err
	}
	if len(data) > max || !utf8.Valid(data) {
		return "", errors.New("stdin is too large or not valid UTF-8")
	}
	return string(data), nil
}
