// Package mention describes the files a user explicitly selects for one
// prompt. Disk reads belong to the client, never to a provider or the server.
package mention

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	MaxFiles = 100
	MaxBytes = 64_000
)

var (
	ErrIndex     = errors.New("一覧にある添付の番号を指定してください")
	ErrPath      = errors.New("作業先からの相対パスを指定してください")
	ErrLines     = errors.New("行は #L12 または #L12-L30 の形でファイル名に続けて指定してください")
	ErrSize      = errors.New("添付は合計64,000バイトまでです。行範囲を絞ってください")
	ErrLimit     = errors.New("添付は1回の送信につき100件までです")
	ErrText      = errors.New("UTF-8のテキストファイルかフォルダを指定してください")
	ErrNote      = errors.New("コメントは1行4,096バイト以内で指定してください")
	ErrDirectory = errors.New("添付時と作業先が違います。添付を解除して選び直してください")
)

// First and Last are inclusive and one-based. Two zeros select the whole file.
type Location struct {
	Path  string `json:"path"`
	First int    `json:"first_line,omitempty"`
	Last  int    `json:"last_line,omitempty"`
}

type Reference struct {
	Location
	Comment string `json:"comment,omitempty"`
	Folder  bool   `json:"folder,omitempty"`
}

type Item struct {
	Reference
	Text string `json:"text,omitempty"`
}

// Reader restricts file selection to one checkout.
type Reader interface {
	Read(context.Context, string, Location) (text string, folder bool, err error)
}

func printable(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || unicode.Is(unicode.Bidi_Control, r)
	})
}

func (l Location) Validate() error {
	if !filepath.IsLocal(l.Path) || filepath.Clean(l.Path) != l.Path || !printable(l.Path) || len(l.Path) > 4096 {
		return ErrPath
	}
	for part := range strings.SplitSeq(filepath.ToSlash(l.Path), "/") {
		if strings.EqualFold(part, ".git") {
			return ErrPath
		}
	}
	if l.First < 0 || l.First > l.Last || l.First == 0 && l.Last != 0 || l.Last > 1<<31-1 {
		return ErrLines
	}
	return nil
}

func (l Location) String() string {
	if l.First == 0 {
		return l.Path
	}
	if l.First == l.Last {
		return fmt.Sprintf("%s#L%d", l.Path, l.First)
	}
	return fmt.Sprintf("%s#L%d-L%d", l.Path, l.First, l.Last)
}

func lineNumber(s string) (int, error) {
	n, err := strconv.ParseUint(s, 10, 31)
	if err != nil || strings.HasPrefix(s, "0") {
		return 0, ErrLines
	}
	return int(n), nil
}

// Parse keeps spaces inside paths and uses a distinct delimiter for a
// review comment. An invalid line selector must never select the full file.
func Parse(arg string) (Location, string, error) {
	raw, comment, annotated := strings.Cut(arg, " -- ")
	raw = strings.TrimSpace(raw)
	comment = strings.TrimSpace(comment)
	if annotated && (comment == "" || len(comment) > 4096 || !printable(comment)) {
		return Location{}, "", ErrNote
	}
	name, anchor, selected := strings.Cut(raw, "#L")
	l := Location{Path: strings.TrimPrefix(name, "./")}
	if selected {
		first, last, ranged := strings.Cut(anchor, "-L")
		n, err := lineNumber(first)
		if err != nil {
			return Location{}, "", err
		}
		l.First, l.Last = n, n
		if ranged {
			l.Last, err = lineNumber(last)
			if err != nil {
				return Location{}, "", err
			}
		}
	}
	if err := l.Validate(); err != nil {
		return Location{}, "", err
	}
	return l, comment, nil
}
