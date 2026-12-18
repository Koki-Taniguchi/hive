package terminal

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/mention"
)

const maxDrafts = 100

const draftHelp = `/draft save 本文         下書きと添付を退避
/draft [list]            退避した下書きの一覧
/draft pop [番号]        下書きと添付を復元して入力欄に戻す
/draft drop 番号         下書きを破棄`

type savedDraft struct {
	text  string
	files mention.Batch
}

type draftBox struct {
	items []savedDraft
}

func (b *draftBox) save(text string, files mention.Batch) (int, error) {
	if strings.TrimSpace(text) == "" {
		return 0, errors.New("退避する本文を指定してください。/draft save 本文")
	}
	if len(b.items) >= maxDrafts {
		return 0, fmt.Errorf("下書きは %d 件まで退避できます。不要な下書きを /draft drop で削除してください", maxDrafts)
	}
	b.items = append(b.items, savedDraft{text: text, files: files})
	return len(b.items), nil
}

func (b *draftBox) pop(index int) (savedDraft, error) {
	if len(b.items) == 0 {
		return savedDraft{}, errors.New("退避した下書きはありません")
	}
	if index == 0 {
		index = len(b.items)
	}
	if index < 1 || index > len(b.items) {
		return savedDraft{}, errors.New("下書きの番号を確認してください")
	}
	item := b.items[index-1]
	b.items = append(b.items[:index-1], b.items[index:]...)
	return item, nil
}

func (b *draftBox) drop(index int) error {
	_, err := b.pop(index)
	return err
}

func (c Client) handleDraft(d *dialogue, box *draftBox, arg string, hasEditor bool) (restored string, err error) {
	st := c.style()
	action, rest := split(arg)
	switch action {
	case "", "list":
		if rest != "" {
			return "", errors.New(draftHelp)
		}
		if len(box.items) == 0 {
			fmt.Fprintf(c.Out, "退避した下書きはありません\n%s\n", draftHelp)
			return "", nil
		}
		for i, item := range box.items {
			preview := field(item.text)
			if len([]rune(preview)) > 60 {
				preview = string([]rune(preview)[:60]) + "…"
			}
			extra := ""
			if !item.files.Empty() {
				extra = fmt.Sprintf("  %s", st.dim(fmt.Sprintf("+添付%d", item.files.Len())))
			}
			fmt.Fprintf(c.Out, "%s  %s%s\n", st.bold(fmt.Sprintf("%2d", i+1)), preview, extra)
		}
		fmt.Fprintf(c.Out, "%s\n", st.dim(fmt.Sprintf("下書き %d/%d 件  /draft pop [番号] で復元", len(box.items), maxDrafts)))
		return "", nil
	case "save":
		n, err := box.save(rest, d.files)
		if err != nil {
			return "", err
		}
		filesCount := d.files.Len()
		d.files = mention.Batch{}
		if filesCount > 0 {
			fmt.Fprintf(c.Out, "下書き %d を退避しました（添付 %d 件を含む）\n", n, filesCount)
		} else {
			fmt.Fprintf(c.Out, "下書き %d を退避しました\n", n)
		}
		return "", nil
	case "pop":
		idx := 0
		if rest != "" {
			n, convErr := strconv.Atoi(rest)
			if convErr != nil || strconv.Itoa(n) != rest || n < 1 {
				return "", errors.New("下書きの番号を確認してください")
			}
			idx = n
		}
		item, err := box.pop(idx)
		if err != nil {
			return "", err
		}
		d.files = item.files
		if hasEditor {
			fmt.Fprintln(c.Out, st.dim("下書きを入力欄に復元しました"))
			return item.text, nil
		}
		fmt.Fprintf(c.Out, "下書きを復元しました:\n%s\n", Safe(item.text))
		return "", nil
	case "drop":
		n, convErr := strconv.Atoi(rest)
		if convErr != nil || strconv.Itoa(n) != rest || n < 1 {
			return "", errors.New("下書きの番号を確認してください")
		}
		if err := box.drop(n); err != nil {
			return "", err
		}
		fmt.Fprintf(c.Out, "下書き %d を破棄しました\n", n)
		return "", nil
	default:
		return "", errors.New(draftHelp)
	}
}
