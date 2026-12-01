package service

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/sabadia/dlm-server/internal/domain"
)

// ContentFile is a finished file of a task, opened for sending to a client.
// The caller closes File.
type ContentFile struct {
	File *os.File
	// Name is the file's base name, for the client to save it under.
	Name    string
	Size    int64
	ModTime time.Time
}

// OpenContent opens a finished file of a task so it can be sent to a client
// (the web UI saving it to the browser's machine).
//
// Only a completed task has its files in place (409 task.not_completed
// otherwise). A task that is one file needs no file index; one that is a folder
// (a torrent) needs the index of the file wanted, or has exactly one. The path
// is resolved through symlinks and must stay inside the task's own location, so
// a link planted in the download directory cannot lead anywhere else. Only a
// regular file is opened.
func (s *TaskService) OpenContent(ctx context.Context, id string, file *int) (*ContentFile, error) {
	t, err := s.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if t.Status != domain.StatusCompleted {
		return nil, domain.ConflictCode("task.not_completed", map[string]string{"taskId": id, "status": string(t.Status)},
			"service: task %q is %s: only the files of a completed task can be downloaded", id, t.Status)
	}
	final, _, ok := taskPaths(t)
	if !ok {
		return nil, missingFile(id)
	}
	info, err := os.Lstat(final)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, missingFile(id)
		}
		return nil, fmt.Errorf("service: stat task %q file: %w", id, err)
	}

	// target is the file to send, root the place it must stay inside.
	target, root := final, t.Dir
	if info.IsDir() {
		rel, err := folderFile(t, file)
		if err != nil {
			return nil, err
		}
		target, root = filepath.Join(final, rel), final
	} else if file != nil && *file != 0 {
		return nil, domain.InvalidArgumentCode("task.unknown_file", map[string]string{"taskId": id, "index": strconv.Itoa(*file)},
			"service: task %q is one file; there is no file %d", id, *file)
	}
	return openInside(id, target, root)
}

// folderFile returns the path, relative to the task's folder, of the file a
// request names.
func folderFile(t *domain.Task, file *int) (string, error) {
	var files []domain.File
	if t.Resource != nil {
		files = t.Resource.Files
	}
	if len(files) == 0 {
		return "", missingFile(t.ID)
	}
	var f *domain.File
	switch {
	case file != nil:
		for i := range files {
			if files[i].Index == *file {
				f = &files[i]
			}
		}
		if f == nil {
			return "", domain.InvalidArgumentCode("task.unknown_file", map[string]string{"taskId": t.ID, "index": strconv.Itoa(*file)},
				"service: task %q has no file %d", t.ID, *file)
		}
	case len(files) == 1:
		f = &files[0]
	default:
		return "", domain.InvalidArgumentCode("task.file_required", map[string]string{"taskId": t.ID},
			"service: task %q has %d files: say which one with the file index", t.ID, len(files))
	}
	rel := filepath.Join(filepath.FromSlash(f.Path), f.Name)
	if !filepath.IsLocal(rel) {
		return "", missingFile(t.ID)
	}
	return rel, nil
}

// openInside opens target if, with every symlink resolved, it is a regular
// file below root.
func openInside(id, target, root string) (*ContentFile, error) {
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return nil, missingFile(id)
	}
	resolved, err := filepath.EvalSymlinks(target)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, missingFile(id)
		}
		return nil, fmt.Errorf("service: resolve task %q file: %w", id, err)
	}
	if rel, err := filepath.Rel(realRoot, resolved); err != nil || !filepath.IsLocal(rel) {
		return nil, missingFile(id)
	}
	if fi, err := os.Stat(resolved); err != nil || !fi.Mode().IsRegular() {
		return nil, missingFile(id)
	}
	f, err := os.Open(resolved) //nolint:gosec // resolved and checked to lie inside the task's own location
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, missingFile(id)
		}
		return nil, fmt.Errorf("service: open task %q file: %w", id, err)
	}
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		_ = f.Close() //nolint:errcheck // nothing was read
		return nil, missingFile(id)
	}
	return &ContentFile{File: f, Name: filepath.Base(target), Size: fi.Size(), ModTime: fi.ModTime()}, nil
}

func missingFile(id string) error {
	return domain.NotFoundCode("task.file_missing", map[string]string{"taskId": id},
		"service: the file of task %q is not on disk (moved or deleted)", id)
}
