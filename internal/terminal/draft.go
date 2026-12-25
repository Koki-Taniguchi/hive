package terminal

import (
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/lineinput"
	"github.com/Koki-Taniguchi/hive/internal/mention"
)

const maxDrafts = 100

const draftHelp = `/draft save <text>       Stash draft text and attachments
/draft [list]            List saved drafts
/draft pop [index]       Restore draft & attachments into composer
/draft drop <index>      Delete a saved draft`

type savedDraft struct {
	text  string
	files mention.Batch
}

type draftBox struct {
	items []savedDraft
}

func (b *draftBox) save(text string, files mention.Batch) (int, error) {
	if strings.TrimSpace(text) == "" {
		return 0, errors.New("specify draft text: /draft save <text>")
	}
	if len(b.items) >= maxDrafts {
		return 0, fmt.Errorf("draft limit reached (%d); remove old ones with /draft drop", maxDrafts)
	}
	b.items = append(b.items, savedDraft{text: text, files: files})
	return len(b.items), nil
}

func (b *draftBox) pop(index int) (savedDraft, error) {
	if len(b.items) == 0 {
		return savedDraft{}, errors.New("no saved drafts")
	}
	if index == 0 {
		index = len(b.items)
	}
	if index < 1 || index > len(b.items) {
		return savedDraft{}, errors.New("invalid draft number")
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
			fmt.Fprintf(c.Out, "No saved drafts\n%s\n", draftHelp)
			return "", nil
		}
		for i, item := range box.items {
			preview := field(lineinput.CollapseImages(item.text))
			if len([]rune(preview)) > 60 {
				preview = string([]rune(preview)[:60]) + "…"
			}
			extra := ""
			if !item.files.Empty() {
				extra = fmt.Sprintf("  %s", st.dim(fmt.Sprintf("+%d files", item.files.Len())))
			}
			fmt.Fprintf(c.Out, "%s  %s%s\n", st.bold(fmt.Sprintf("%2d", i+1)), preview, extra)
		}
		fmt.Fprintf(c.Out, "%s\n", st.dim(fmt.Sprintf("%d/%d drafts  /draft pop [index] to restore", len(box.items), maxDrafts)))
		return "", nil
	case "save":
		n, err := box.save(rest, d.files)
		if err != nil {
			return "", err
		}
		filesCount := d.files.Len()
		d.files = mention.Batch{}
		if filesCount > 0 {
			fmt.Fprintf(c.Out, "Saved draft #%d (with %d attachments)\n", n, filesCount)
		} else {
			fmt.Fprintf(c.Out, "Saved draft #%d\n", n)
		}
		return "", nil
	case "pop":
		idx := 0
		if rest != "" {
			n, convErr := strconv.Atoi(rest)
			if convErr != nil || strconv.Itoa(n) != rest || n < 1 {
				return "", errors.New("invalid draft number")
			}
			idx = n
		}
		item, err := box.pop(idx)
		if err != nil {
			return "", err
		}
		d.files = item.files
		if hasEditor {
			fmt.Fprintln(c.Out, st.dim("Restored draft into composer"))
			return item.text, nil
		}
		fmt.Fprintf(c.Out, "Restored draft:\n%s\n", Safe(item.text))
		return "", nil
	case "drop":
		n, convErr := strconv.Atoi(rest)
		if convErr != nil || strconv.Itoa(n) != rest || n < 1 {
			return "", errors.New("invalid draft number")
		}
		if err := box.drop(n); err != nil {
			return "", err
		}
		fmt.Fprintf(c.Out, "Dropped draft #%d\n", n)
		return "", nil
	default:
		return "", errors.New(draftHelp)
	}
}
