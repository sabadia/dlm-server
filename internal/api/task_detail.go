package api

import (
	"context"
	"mime"
	"net/http"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"

	"github.com/sabadia/dlm-server/internal/domain"
)

// SegmentList is the response of list-task-segments.
type SegmentList struct {
	Segments []domain.Segment `json:"segments" doc:"The byte ranges of the download in file order, as last checkpointed (about once a second while the task runs). Empty for engines that do not split the file and for tasks that have not started."`
}

// SetTaskFilesBody is the request of update-task-files.
type SetTaskFilesBody struct {
	Selected []int `json:"selected" minItems:"1" doc:"The indexes of the files to download; every other file of the task is skipped. At least one file must stay selected."`
}

func (s *Server) registerTaskDetail() {
	Register(s, huma.Operation{
		OperationID: "list-task-segments",
		Method:      http.MethodGet,
		Path:        "/v1/tasks/{id}/segments",
		Summary:     "List a task's segments",
		Description: "The byte ranges a task downloads in parallel and how much of each is done: the data of a segments map.",
		Tags:        []string{tagTasks},
		Errors:      []int{http.StatusNotFound, http.StatusServiceUnavailable},
	}, s.listTaskSegments)

	Register(s, huma.Operation{
		OperationID: "update-task-files",
		Method:      http.MethodPatch,
		Path:        "/v1/tasks/{id}/files",
		Summary:     "Choose the files of a task",
		Description: "Changes which files of a multi-file task (a torrent) are downloaded, also after it was created. " +
			"The task's size follows the selection and the next run downloads exactly the selected files; " +
			"files already downloaded and no longer selected stay on disk. Active and completed tasks cannot change " +
			"(409 task.files_locked: pause the task first, restart a completed one); an unknown index or an empty selection is 422.",
		Tags:   []string{tagTasks},
		Errors: []int{http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity, http.StatusServiceUnavailable},
	}, s.updateTaskFiles)

	Register(s, huma.Operation{
		OperationID: "download-task-file",
		Method:      http.MethodGet,
		Path:        "/v1/tasks/{id}/content",
		Summary:     "Download a finished file",
		Description: "Streams a file of a completed task to the client, with Range support so an interrupted download can resume. " +
			"A task that is one file needs no file index; a task that is a folder (a torrent) needs the index of the file wanted, or has exactly one. " +
			"The answer is always an attachment of type application/octet-stream, so a browser saves it and never renders it. " +
			"409 task.not_completed while the task is not done; 404 task.file_missing when the file was moved or deleted; 422 task.file_required or task.unknown_file. " +
			"Not available to a browser-extension token.",
		Tags: []string{tagTasks},
		Responses: map[string]*huma.Response{
			"200": {Description: "The file.", Content: map[string]*huma.MediaType{"application/octet-stream": {Schema: &huma.Schema{Type: "string", Format: "binary"}}}},
			"206": {Description: "The byte range asked for with a Range header.", Content: map[string]*huma.MediaType{"application/octet-stream": {Schema: &huma.Schema{Type: "string", Format: "binary"}}}},
		},
		Errors: []int{http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity, http.StatusRequestedRangeNotSatisfiable, http.StatusServiceUnavailable},
	}, s.downloadTaskFile)

	Register(s, huma.Operation{
		OperationID: "get-task-torrent",
		Method:      http.MethodGet,
		Path:        "/v1/tasks/{id}/torrent",
		Summary:     "Describe a torrent task",
		Description: "The swarm of a torrent task: state, info hash, trackers, connected peers, bytes shared and the share ratio. " +
			"Live while the task runs; otherwise what its last run saved (state stopped). " +
			"404 task.no_torrent for a task of another engine or a torrent that never ran.",
		Tags:   []string{tagTasks},
		Errors: []int{http.StatusNotFound, http.StatusServiceUnavailable},
	}, s.getTaskTorrent)
}

// taskContentInput is the request of download-task-file.
type taskContentInput struct {
	ID   string `path:"id" doc:"Task ID."`
	File int    `query:"file" minimum:"-1" default:"-1" doc:"Index of the file to download, for a task that is a folder of files (-1: not given, for a task that is one file)."`
}

func (s *Server) downloadTaskFile(ctx context.Context, in *taskContentInput) (*huma.StreamResponse, error) {
	if s.tasks == nil {
		return nil, errServicesUnavailable()
	}
	var file *int
	if in.File >= 0 {
		file = &in.File
	}
	cf, err := s.tasks.OpenContent(ctx, in.ID, file)
	if err != nil {
		return nil, s.fail(ctx, "download-task-file", err, locBody)
	}
	return &huma.StreamResponse{Body: func(hc huma.Context) {
		defer cf.File.Close() //nolint:errcheck // read-only file
		r, w := humago.Unwrap(hc)
		h := w.Header()
		// Whatever the file is, it is saved and never shown: this origin also
		// holds the web UI and its session, so a downloaded page must not run.
		h.Set("Content-Type", "application/octet-stream")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Content-Security-Policy", "sandbox")
		h.Set("Cache-Control", "private, no-cache")
		disposition := mime.FormatMediaType("attachment", map[string]string{"filename": cf.Name})
		if disposition == "" {
			disposition = "attachment"
		}
		h.Set("Content-Disposition", disposition)
		http.ServeContent(w, r, cf.Name, cf.ModTime, cf.File)
	}}, nil
}

func (s *Server) listTaskSegments(ctx context.Context, in *taskPathInput) (*struct{ Body SegmentList }, error) {
	if s.tasks == nil {
		return nil, errServicesUnavailable()
	}
	segs, err := s.tasks.Segments(ctx, in.ID)
	if err != nil {
		return nil, s.fail(ctx, "list-task-segments", err, locBody)
	}
	if segs == nil {
		segs = []domain.Segment{}
	}
	return &struct{ Body SegmentList }{Body: SegmentList{Segments: segs}}, nil
}

func (s *Server) updateTaskFiles(ctx context.Context, in *struct {
	ID   string `path:"id" doc:"Task ID."`
	Body SetTaskFilesBody
},
) (*taskOutput, error) {
	if s.tasks == nil {
		return nil, errServicesUnavailable()
	}
	t, err := s.tasks.SetFiles(ctx, in.ID, in.Body.Selected)
	if err != nil {
		return nil, s.fail(ctx, "update-task-files", err, locBody)
	}
	return &taskOutput{Body: redactTaskFor(ctx, t)}, nil
}

func (s *Server) getTaskTorrent(ctx context.Context, in *taskPathInput) (*struct{ Body *domain.TorrentInfo }, error) {
	if s.tasks == nil {
		return nil, errServicesUnavailable()
	}
	info, err := s.tasks.Torrent(ctx, in.ID)
	if err != nil {
		return nil, s.fail(ctx, "get-task-torrent", err, locBody)
	}
	return &struct{ Body *domain.TorrentInfo }{Body: info}, nil
}
