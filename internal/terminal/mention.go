package terminal

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/Koki-Taniguchi/hive/internal/domain"
	"github.com/Koki-Taniguchi/hive/internal/mention"
)

const fileHelp = `/mention パス[#L12-L20] [-- コメント]
/mention --show 番号    選択した内容を確認
/mention --remove 番号  1件を外す
/mention --clear        すべて外す`

func fileLabel(r mention.Reference) string {
	label := field(r.String())
	if r.Folder {
		label += "（フォルダのパスのみ）"
	}
	if r.Comment != "" {
		label += " -- " + field(r.Comment)
	}
	return label
}

func (c Client) selectionDir(ctx context.Context, d dialogue) (string, error) {
	if d.scratch || d.worktree {
		return "", domain.ErrAttachmentWorkspace
	}
	id := d.id
	if id == "" {
		id = d.reuse
	}
	if id == "" {
		return d.dir, nil
	}
	v, err := c.checkedStatus(ctx, id)
	if err != nil {
		return "", err
	}
	if v.Thread.Project != d.dir {
		return "", mention.ErrDirectory
	}
	return v.Thread.Dir(), nil
}

func (c Client) mention(ctx context.Context, d *dialogue, arg string) error {
	cmd, tail := split(arg)
	switch cmd {
	case "":
		for i, ref := range d.files.References() {
			fmt.Fprintf(c.Out, "%d  %s\n", i+1, fileLabel(ref))
		}
		fmt.Fprintf(c.Out, "次の送信に添付 %d件  %d / %d バイト\n%s\n", d.files.Len(), len(d.files.Content()), mention.MaxBytes, fileHelp)
		return nil
	case "--clear":
		if tail != "" {
			return errors.New(fileHelp)
		}
		d.files = mention.Batch{}
		fmt.Fprintln(c.Out, "添付をすべて外しました")
		return nil
	case "--show", "--remove":
		n, err := strconv.Atoi(tail)
		if err != nil || strconv.Itoa(n) != tail {
			return mention.ErrIndex
		}
		if cmd == "--remove" {
			d.files, err = d.files.Remove(n)
			if err == nil {
				fmt.Fprintf(c.Out, "添付 %d を外しました\n", n)
			}
			return err
		}
		item, err := d.files.At(n)
		if err != nil {
			return err
		}
		fmt.Fprintf(c.Out, "%d  %s\n", n, fileLabel(item.Reference))
		if item.Text != "" {
			fmt.Fprint(c.Out, Safe(item.Text))
			if !strings.HasSuffix(item.Text, "\n") {
				fmt.Fprintln(c.Out)
			}
		}
		return nil
	default:
		if strings.HasPrefix(cmd, "--") {
			return errors.New(fileHelp)
		}
		dir, err := c.selectionDir(ctx, *d)
		if err != nil {
			return err
		}
		d.files, err = d.files.Attach(ctx, c.Files, dir, arg)
		if err != nil {
			return err
		}
		item, _ := d.files.At(d.files.Len())
		fmt.Fprintf(c.Out, "添付 %d  %s\n", d.files.Len(), fileLabel(item.Reference))
		return nil
	}
}
