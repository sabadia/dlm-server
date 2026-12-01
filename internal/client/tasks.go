package client

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// batchResponse is the body of the bulk operations.
type batchResponse struct {
	Results []BatchItem `json:"results"`
}

func taskPath(id string, rest ...string) string {
	return "/v1/tasks/" + url.PathEscape(id) + strings.Join(rest, "")
}

// ResolveTask calls resolve-task (POST /v1/resolve).
func (c *Client) ResolveTask(ctx context.Context, req ResolveRequest) (*ResolveResult, error) {
	var out ResolveResult
	if err := c.do(ctx, http.MethodPost, "/v1/resolve", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateTask calls create-task (POST /v1/tasks).
func (c *Client) CreateTask(ctx context.Context, req CreateTaskRequest) (*Task, error) {
	var out Task
	if err := c.do(ctx, http.MethodPost, "/v1/tasks", req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// CreateTasks calls create-tasks (POST /v1/tasks/batch). Items fail
// independently; the result has one item per request, in order.
func (c *Client) CreateTasks(ctx context.Context, reqs []CreateTaskRequest) ([]BatchItem, error) {
	return c.CreateTasksExpanded(ctx, reqs, false)
}

// CreateTasksExpanded is CreateTasks with expandPatterns: with expand set a
// range in a URL (file[001-100].jpg) becomes one task per value, and the
// result has one item per expanded task.
func (c *Client) CreateTasksExpanded(ctx context.Context, reqs []CreateTaskRequest, expand bool) ([]BatchItem, error) {
	in := struct {
		Items          []CreateTaskRequest `json:"items"`
		ExpandPatterns bool                `json:"expandPatterns,omitempty"`
	}{Items: reqs, ExpandPatterns: expand}
	var out batchResponse
	if err := c.do(ctx, http.MethodPost, "/v1/tasks/batch", in, &out); err != nil {
		return nil, err
	}
	return out.Results, nil
}

// ListTasks calls list-tasks (GET /v1/tasks) and returns one page.
func (c *Client) ListTasks(ctx context.Context, opts ListTasksOptions) (*TaskPage, error) {
	q := url.Values{}
	if opts.QueueID != "" {
		q.Set("queueId", opts.QueueID)
	}
	if len(opts.Status) > 0 {
		q.Set("status", strings.Join(opts.Status, ","))
	}
	if opts.Search != "" {
		q.Set("q", opts.Search)
	}
	if opts.Sort != "" {
		q.Set("sort", opts.Sort)
	}
	for k, v := range map[string]string{
		"order": opts.Order, "engine": opts.Engine, "label": opts.Label, "category": opts.Category,
		"createdAfter": opts.CreatedAfter, "createdBefore": opts.CreatedBefore,
		"completedAfter": opts.CompletedAfter, "completedBefore": opts.CompletedBefore,
	} {
		if v != "" {
			q.Set(k, v)
		}
	}
	if opts.MinSize != nil {
		q.Set("minSize", strconv.FormatInt(*opts.MinSize, 10))
	}
	if opts.MaxSize != nil {
		q.Set("maxSize", strconv.FormatInt(*opts.MaxSize, 10))
	}
	if opts.Total {
		q.Set("total", "true")
	}
	if opts.Limit > 0 {
		q.Set("limit", strconv.Itoa(opts.Limit))
	}
	if opts.Cursor != "" {
		q.Set("cursor", opts.Cursor)
	}
	path := "/v1/tasks"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var out TaskPage
	if err := c.do(ctx, http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// GetTask calls get-task (GET /v1/tasks/{id}).
func (c *Client) GetTask(ctx context.Context, id string) (*Task, error) {
	return c.taskCall(ctx, http.MethodGet, taskPath(id), nil)
}

// UpdateTask calls update-task (PATCH /v1/tasks/{id}).
func (c *Client) UpdateTask(ctx context.Context, id string, req UpdateTaskRequest) (*Task, error) {
	var out Task
	if err := c.doAs(ctx, http.MethodPatch, taskPath(id), mergePatchType, req, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// MoveTask calls move-task (POST /v1/tasks/{id}/move).
func (c *Client) MoveTask(ctx context.Context, id, queueID string) (*Task, error) {
	in := struct {
		QueueID string `json:"queueId"`
	}{QueueID: queueID}
	return c.taskCall(ctx, http.MethodPost, taskPath(id, "/move"), in)
}

// ReorderTask calls reorder-task (POST /v1/tasks/{id}/reorder).
func (c *Client) ReorderTask(ctx context.Context, id string, position int) (*Task, error) {
	return c.taskCall(ctx, http.MethodPost, taskPath(id, "/reorder"), positionBody{Position: position})
}

// PauseTasks calls pause-tasks (POST /v1/tasks/pause).
func (c *Client) PauseTasks(ctx context.Context, sel TaskSelection) ([]BatchItem, error) {
	return c.bulk(ctx, "/v1/tasks/pause", sel)
}

// ResumeTasks calls resume-tasks (POST /v1/tasks/resume).
func (c *Client) ResumeTasks(ctx context.Context, sel TaskSelection) ([]BatchItem, error) {
	return c.bulk(ctx, "/v1/tasks/resume", sel)
}

// DeleteTasks calls delete-tasks (POST /v1/tasks/delete); files also
// deletes the tasks' files.
func (c *Client) DeleteTasks(ctx context.Context, sel TaskSelection, files bool) ([]BatchItem, error) {
	in := struct {
		TaskSelection
		Files bool `json:"files,omitempty"`
	}{TaskSelection: sel, Files: files}
	return c.bulk(ctx, "/v1/tasks/delete", in)
}

// RestartTask calls restart-task (POST /v1/tasks/{id}/restart).
func (c *Client) RestartTask(ctx context.Context, id string) (*Task, error) {
	return c.taskCall(ctx, http.MethodPost, taskPath(id, "/restart"), nil)
}

// StopSeeding calls stop-seeding (POST /v1/tasks/{id}/stop-seeding): a
// torrent that has all its data stops seeding and its task completes.
func (c *Client) StopSeeding(ctx context.Context, id string) (*Task, error) {
	return c.taskCall(ctx, http.MethodPost, taskPath(id, "/stop-seeding"), nil)
}

// DeleteTask calls delete-task (DELETE /v1/tasks/{id}); files also
// deletes the task's files.
func (c *Client) DeleteTask(ctx context.Context, id string, files bool) error {
	path := taskPath(id)
	if files {
		path += "?files=true"
	}
	return c.do(ctx, http.MethodDelete, path, nil, nil)
}

// TaskEffectiveSettings calls get-task-effective-settings
// (GET /v1/tasks/{id}/settings/effective).
func (c *Client) TaskEffectiveSettings(ctx context.Context, id string) (*EffectiveSettings, error) {
	var out EffectiveSettings
	if err := c.do(ctx, http.MethodGet, taskPath(id, "/settings/effective"), nil, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

type positionBody struct {
	Position int `json:"position"`
}

func (c *Client) taskCall(ctx context.Context, method, path string, in any) (*Task, error) {
	var out Task
	if err := c.do(ctx, method, path, in, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) bulk(ctx context.Context, path string, in any) ([]BatchItem, error) {
	var out batchResponse
	if err := c.do(ctx, http.MethodPost, path, in, &out); err != nil {
		return nil, err
	}
	return out.Results, nil
}

// MoveTasks calls move-tasks (POST /v1/tasks/move).
func (c *Client) MoveTasks(ctx context.Context, sel TaskSelection, queueID string) ([]BatchItem, error) {
	in := struct {
		TaskSelection
		QueueID string `json:"queueId"`
	}{sel, queueID}
	return c.bulk(ctx, "/v1/tasks/move", in)
}

// UpdateTasksRequest is the change of update-tasks; empty fields are left
// alone.
type UpdateTasksRequest struct {
	Priority     string            `json:"priority,omitempty"`
	QueueID      string            `json:"queueId,omitempty"`
	Labels       map[string]string `json:"labels,omitempty"`
	RemoveLabels []string          `json:"removeLabels,omitempty"`
	Settings     json.RawMessage   `json:"settings,omitempty"`
}

// UpdateTasks calls update-tasks (POST /v1/tasks/update).
func (c *Client) UpdateTasks(ctx context.Context, sel TaskSelection, change UpdateTasksRequest) ([]BatchItem, error) {
	in := struct {
		TaskSelection
		UpdateTasksRequest
	}{sel, change}
	return c.bulk(ctx, "/v1/tasks/update", in)
}

// RestartTasks calls restart-tasks (POST /v1/tasks/restart).
func (c *Client) RestartTasks(ctx context.Context, sel TaskSelection) ([]BatchItem, error) {
	return c.bulk(ctx, "/v1/tasks/restart", sel)
}

// RefreshTasks calls refresh-tasks (POST /v1/tasks/refresh).
func (c *Client) RefreshTasks(ctx context.Context, sel TaskSelection) ([]BatchItem, error) {
	return c.bulk(ctx, "/v1/tasks/refresh", sel)
}

// DownloadTaskFile calls download-task-file (GET /v1/tasks/{id}/content) and
// copies the file to w. file is the index of the file of a task that is a
// folder of files; -1 leaves it out, for a task that is one file. It returns
// the name the daemon gives the file and the bytes copied. The request has no
// overall timeout: a big file takes as long as it takes, bounded by ctx.
func (c *Client) DownloadTaskFile(ctx context.Context, id string, file int, w io.Writer) (name string, n int64, err error) {
	path := "/v1/tasks/" + url.PathEscape(id) + "/content"
	if file >= 0 {
		path += "?file=" + strconv.Itoa(file)
	}
	req, err := c.newRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Accept", "application/octet-stream, application/problem+json")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", 0, c.transportError(http.MethodGet, path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", 0, decodeError(resp)
	}
	if _, params, perr := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); perr == nil {
		name = params["filename"]
	}
	n, err = io.Copy(w, resp.Body)
	if err != nil {
		return name, n, fmt.Errorf("client: download %s: %w", path, err)
	}
	return name, n, nil
}
