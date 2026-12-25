package lineinput

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

const imageType = `\.(?i:png|jpe?g|gif|webp)`

var (
	// A terminal pastes a copied image as the path of a file, usually with
	// the special characters escaped as for a shell.
	pastedPath  = regexp.MustCompile(`^/(?:\\.|[^\\])*` + imageType + `$`)
	pastedWord  = regexp.MustCompile(`(?:\\.|[^\\\s])+|\\`)
	escapedRune = regexp.MustCompile(`\\(.)`)
	specialRune = regexp.MustCompile(`[^\w@%+=:,./\x{80}-\x{10FFFF}-]`)

	// A label is hidden behind its number. It only matches an escaped path,
	// so that no other text can hide there.
	imageLabel = regexp.MustCompile(`\[(#Image\d+):(/(?:\\.|[\w@%+=:,./\x{80}-\x{10FFFF}-])*` + imageType + `)\]`)
)

// CollapseImages shows the images of a submitted text as the input box does.
func CollapseImages(text string) string {
	return imageLabel.ReplaceAllString(text, "[$1]")
}

// ImagePaths leaves only the paths of the images, for use in a command line.
func ImagePaths(text string) string {
	var b strings.Builder
	end := 0
	for _, m := range imageLabel.FindAllStringSubmatchIndex(text, -1) {
		if m[0] == end && end > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(text[end:m[0]] + text[m[4]:m[5]])
		end = m[1]
	}
	return b.String() + text[end:]
}

// pastedImages returns the escaped paths in a paste of nothing but existing
// images.
func pastedImages(content string, isFile func(path string) bool) []string {
	if isFile == nil {
		return nil
	}
	paths := pastedWord.FindAllString(content, -1)
	for i, word := range paths {
		path := escapedRune.ReplaceAllString(word, "$1")
		if !pastedPath.MatchString(word) || !isFile(path) {
			return nil
		}
		paths[i] = specialRune.ReplaceAllString(path, `\$0`)
	}
	return paths
}

// newImageToken returns a placeholder that is used neither in text nor by an
// earlier paste.
func (s *editState) newImageToken(text string) string {
	for n := 1; ; n++ {
		name := fmt.Sprintf("[#Image%d", n)
		if !strings.Contains(text, name+"]") && !strings.Contains(text, name+":") && !s.hasPaste(name+"]") {
			return name + "]"
		}
	}
}

func (s *editState) hasPaste(token string) bool {
	return slices.ContainsFunc(s.pastes, func(p pasteBlock) bool { return p.token == token })
}

func imageBlock(token, path string) pasteBlock {
	return pasteBlock{token: token, content: strings.TrimSuffix(token, "]") + ":" + path + "]"}
}

// collapseImages turns the images of a submitted text back into placeholders.
// Texts that were submitted one by one can contain the same number twice.
func (s *editState) collapseImages(text string) string {
	return imageLabel.ReplaceAllStringFunc(text, func(label string) string {
		m := imageLabel.FindStringSubmatch(label)
		token := "[" + m[1] + "]"
		if s.hasPaste(token) {
			token = s.newImageToken(text)
		}
		s.pastes = append(s.pastes, imageBlock(token, m[2]))
		return token
	})
}

func imageLabels(text string) string {
	return strings.Join(imageLabel.FindAllString(text, -1), "")
}
