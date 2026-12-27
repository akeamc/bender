package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"syscall"

	"github.com/google/go-github/v88/github"
	"github.com/sqlbunny/errors"
)

const (
	// GitHub's limit per request.
	annotationBatch    = 50
	annotationsMax     = 200
	annotationsMaxFile = 4 << 20
	annotationMaxTitle = 255
	// GitHub allows 64 KB per field.
	annotationMaxText = 16 << 10
)

// readAnnotations skips bad lines.
func readAnnotations(name string, logs io.Writer) ([]*github.CheckRunAnnotation, error) {
	// Never follow a link or wait on a pipe.
	f, err := os.OpenFile(name, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if os.IsNotExist(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	defer f.Close()
	if stat, err := f.Stat(); err != nil {
		return nil, err
	} else if !stat.Mode().IsRegular() {
		return nil, errors.Errorf("%s is not a regular file", name)
	}

	var res []*github.CheckRunAnnotation
	lines := bufio.NewScanner(io.LimitReader(f, annotationsMaxFile))
	lines.Buffer(nil, annotationsMaxFile+1)
	for n := 1; lines.Scan(); n++ {
		if strings.TrimSpace(lines.Text()) == "" {
			continue
		}
		if len(res) == annotationsMax {
			fmt.Fprintf(logs, "only the first %d annotations are shown\n", annotationsMax)
			break
		}
		a := &github.CheckRunAnnotation{}
		err := json.Unmarshal(lines.Bytes(), a)
		if err == nil {
			err = checkAnnotation(a)
		}
		if err != nil {
			fmt.Fprintf(logs, "skipped annotation on line %d: %v\n", n, err)
			continue
		}
		res = append(res, a)
	}
	return res, lines.Err()
}

// One bad annotation fails its batch.
func checkAnnotation(a *github.CheckRunAnnotation) error {
	p := a.GetPath()
	if p == "" || path.IsAbs(p) || path.Clean(p) != p || p == ".." || strings.HasPrefix(p, "../") {
		return errors.Errorf("bad path %q", p)
	}
	if a.GetMessage() == "" {
		return errors.New("no message")
	}
	switch a.GetAnnotationLevel() {
	case "notice", "warning", "failure":
	default:
		return errors.Errorf("bad annotation_level %q", a.GetAnnotationLevel())
	}
	if a.GetStartLine() < 1 {
		return errors.Errorf("bad start_line %d", a.GetStartLine())
	}
	if a.GetEndLine() < a.GetStartLine() {
		a.EndLine = a.StartLine
	}
	// Columns only work within one line.
	if a.GetStartLine() != a.GetEndLine() || a.GetStartColumn() < 1 || a.GetEndColumn() < a.GetStartColumn() {
		a.StartColumn, a.EndColumn = nil, nil
	}
	cutText(a.Title, annotationMaxTitle)
	cutText(a.Message, annotationMaxText)
	cutText(a.RawDetails, annotationMaxText)
	return nil
}

func cutText(s *string, limit int) {
	if s != nil && len(*s) > limit {
		*s = strings.ToValidUTF8((*s)[:limit-len("…")], "") + "…"
	}
}
