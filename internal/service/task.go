package service

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sabadia/dlm-server/internal/callctx"

	"github.com/sabadia/dlm-server/internal/domain"
	"github.com/sabadia/dlm-server/internal/engine"
	"github.com/sabadia/dlm-server/internal/events"
	"github.com/sabadia/dlm-server/internal/settings"
	"github.com/sabadia/dlm-server/internal/storage"
)

// TaskService implements the task use-cases: resolve, create, list, update,
// move/reorder, pause/resume/restart and delete. It changes task state only
// through domain methods, persists every change, publishes events and wakes
// the scheduler whenever admission may have changed. Running tasks are
// interrupted through Scheduler.Stop; the runner persists their final state.
type TaskService struct {
	d Deps
}

// NewTaskService creates a TaskService. Deps.Engines is required.
func NewTaskService(d Deps) *TaskService {
	return &TaskService{d: d.withDefaults()}
}

// ResolveInput is the input of TaskService.Resolve.
type ResolveInput struct {
	Source domain.Source
	// QueueID selects the queue whose settings apply; empty means Main.
	QueueID string
	// Settings are task-level overrides (validated at the task level).
	Settings settings.Settings
}

// ResolveResult describes what a source would download. ResolveID can be
// passed to TaskService.Create until ExpiresAt to create the task without
// probing again.
type ResolveResult struct {
	ResolveID string          `json:"resolveId"`
	Engine    string          `json:"engine"`
	Source    domain.Source   `json:"source"`
	Resource  domain.Resource `json:"resource"`
	Name      string          `json:"name"`
	ExpiresAt time.Time       `json:"expiresAt"`
	// Formats are the qualities a stream (HLS, DASH, a video page) offers, best
	// first. Pass a format's id as source.mediaHint to download that one.
	Formats []domain.Format `json:"formats,omitempty"`
	// DuplicateOf is set when another task already has this link, or the
	// file name and size the probe found.
	DuplicateOf *DuplicateHint `json:"duplicateOf,omitempty"`
	// Links is set instead when a plugin found several files: there is nothing
	// probed (no resolveId), and name is the page's title. Create a task from
	// each wanted link's source.
	Links []domain.PluginLink `json:"links,omitempty"`
	// AddAll is set with links: add every one without asking.
	AddAll bool `json:"addAll,omitempty"`
}

// DuplicateHint names the task a new download would repeat.
type DuplicateHint struct {
	TaskID string            `json:"taskId"`
	Name   string            `json:"name"`
	Status domain.TaskStatus `json:"status"`
	// Archived is true when the existing task is in the archive.
	Archived bool `json:"archived,omitempty"`
}

// CreateTaskInput are the fields of a new task.
type CreateTaskInput struct {
	// Source is required unless ResolveID is set; with ResolveID the
	// resolved source is used and Source is ignored.
	Source domain.Source
	// ResolveID is a TaskService.Resolve result to create the task from.
	ResolveID string
	// QueueID defaults to Main.
	QueueID string
	// Name is the file name (a base name without directories); empty means
	// the suggested name.
	Name string
	// Dir is the absolute download directory; empty means the effective
	// downloadDir at run time.
	Dir      string
	Settings settings.Settings
	Priority domain.Priority
	Labels   map[string]string
	// Paused creates the task paused instead of queued.
	Paused bool
	// ID, when set, is the new task's id instead of a generated one. A caller
	// that has to store something under the id before the task exists (the
	// cookies of a capture) chooses it; it must be unique.
	ID string
	// AllowDuplicate skips the duplicate check: without it a task for a link,
	// a checksum, or (once resolved) a file name and size that another task
	// already has is refused with domain.ErrConflict.
	AllowDuplicate bool
}

// UpdateTaskInput changes a task. Nil / empty fields are left unchanged.
type UpdateTaskInput struct {
	Name     *string
	Dir      *string
	Priority *domain.Priority
	// Labels replaces all labels (an empty map removes them).
	Labels *map[string]string
	// LabelsSet adds or changes these labels and LabelsRemove drops the
	// named ones, leaving the other labels alone; they apply after Labels.
	LabelsSet    map[string]string
	LabelsRemove []string
	// SettingsPatch is an RFC 7396 JSON merge patch applied to the task's
	// overrides (see settings.MergePatch).
	SettingsPatch []byte
	// Archived moves the task into (true) or out of (false) the archive. Only a
	// completed or failed task can be archived.
	Archived *bool
}

// DeleteOptions controls TaskService.Delete.
type DeleteOptions struct {
	// Files also removes the task's partial (.part) and final file from its
	// download directory.
	Files bool
}

// Resolve probes a source with the effective settings (Defaults ⊕ Global ⊕
// Queue ⊕ in.Settings) and caches the probe under a resolve ID. An unknown
// queue matches domain.ErrNotFound; an invalid or unsupported source,
// invalid settings, or a failed probe match domain.ErrInvalidArgument (a
// probe failure also unwraps to the *engine.Error describing it).
func (s *TaskService) Resolve(ctx context.Context, in ResolveInput) (*ResolveResult, error) {
	if err := resolveQueueRef(ctx, s.d.Store, &in.QueueID); err != nil {
		return nil, err
	}
	queueID := cmpOr(in.QueueID, domain.MainQueueID)
	if err := in.Source.Validate(); err != nil {
		return nil, fmt.Errorf("service: resolve: %w", err)
	}
	if err := validateLevel(in.Settings, settings.LevelTask); err != nil {
		return nil, err
	}
	eff, err := effective(ctx, s.d, queueID, in.Settings)
	if err != nil {
		return nil, err
	}
	found, err := s.applyPlugins(withBrowserUsage(ctx, eff.Settings), in.Source)
	if err != nil {
		return nil, err
	}
	if len(found.Links) > 0 {
		return &ResolveResult{Source: in.Source, Name: found.Title, Links: found.Links, AddAll: found.AddAll}, nil
	}
	in.Source = found.Source
	eng, err := s.d.Engines.Select(in.Source)
	if err != nil {
		return nil, fmt.Errorf("service: resolve: %w", err)
	}
	probe, err := eng.Resolve(ctx, engine.Request{Source: in.Source, Settings: eff.Settings})
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, fmt.Errorf("service: resolve: %w", ctxErr)
		}
		return nil, domain.InvalidArgument("service: resolve %q: %w", in.Source.CurrentURL, err)
	}
	res := &ResolveResult{
		Engine:   probe.Engine,
		Source:   probe.Source,
		Resource: probe.Resource,
		Name:     strings.TrimSpace(probe.Suggested),
		Formats:  probe.Formats,
	}
	if dup, err := s.d.Store.Tasks().FindDuplicate(ctx, storage.DuplicateQuery{
		URLs: []string{probe.Source.CurrentURL, probe.Source.OriginalURL}, Name: res.Name, Size: probe.Resource.Size,
	}); err == nil && dup != nil {
		res.DuplicateOf = &DuplicateHint{TaskID: dup.ID, Name: dup.Name, Status: dup.Status, Archived: dup.Archived}
	}
	res.ResolveID = s.d.Resolves.Put(probe)
	res.ExpiresAt = s.d.now().Add(s.d.Resolves.TTL())
	return res, nil
}

// Create adds a task at the end of its queue, queued (or paused when
// in.Paused) and wakes the scheduler. With in.ResolveID the cached probe is
// taken (an expired or unknown ID matches domain.ErrNotFound), its engine,
// source, resource and name are copied onto the task, and the probe is
// handed to the Runner for the first run. Otherwise the source must be
// supported by an engine. Invalid input matches domain.ErrInvalidArgument;
// an unknown queue matches domain.ErrNotFound.
func (s *TaskService) Create(ctx context.Context, in CreateTaskInput) (*domain.Task, error) {
	// Its probe, and everything after, is work for this task: its own cookies,
	// and the limits of whoever started it.
	in.Labels = stampOrigin(ctx, in.Labels)
	if in.ID != "" {
		ctx = callctx.With(ctx, callctx.Caller{TaskID: in.ID})
	}
	if err := resolveQueueRef(ctx, s.d.Store, &in.QueueID); err != nil {
		return nil, err
	}
	queueID := cmpOr(in.QueueID, domain.MainQueueID)
	if in.ResolveID == "" {
		eff, err := effective(ctx, s.d, queueID, in.Settings)
		if err != nil {
			return nil, err
		}
		found, err := s.applyPlugins(withBrowserUsage(ctx, eff.Settings), in.Source)
		if err != nil {
			return nil, err
		}
		if n := len(found.Links); n > 0 {
			return nil, domain.InvalidArgumentCode("plugin.multiple_links",
				map[string]string{"plugin": found.Plugin, "count": strconv.Itoa(n)},
				"service: create task: plugin %s found %d files; look the link up and choose from them", found.Plugin, n)
		}
		if in.Source = found.Source; in.Name == "" {
			in.Name = found.Name
		}
	}
	if err := validateName(in.Name); err != nil {
		return nil, err
	}
	dir, err := cleanDir(in.Dir)
	if err != nil {
		return nil, err
	}
	if _, err := s.d.Store.Queues().Get(ctx, queueID); err != nil {
		return nil, fmt.Errorf("service: create task: %w", err)
	}
	params := domain.NewTaskParams{
		QueueID: queueID, Name: in.Name, Source: in.Source,
		Settings: in.Settings, Priority: in.Priority, Labels: in.Labels,
	}
	var peeked *engine.Probe
	if in.ResolveID == "" {
		eng, err := s.d.Engines.Select(in.Source)
		if err != nil {
			return nil, fmt.Errorf("service: create task: %w", err)
		}
		params.Engine = eng.Name()
	} else {
		// Build and validate the task from a peek first, so a rejected
		// request does not consume the resolve result.
		if peeked, err = s.d.Resolves.Peek(in.ResolveID); err != nil {
			return nil, fmt.Errorf("service: create task: %w", err)
		}
		params.Engine, params.Source = peeked.Engine, peeked.Source
	}
	t, err := s.buildTask(cmpOr(in.ID, s.d.NewID()), params, peeked, dir, in.Paused)
	if err != nil {
		return nil, err
	}
	if !in.AllowDuplicate {
		if err := s.checkDuplicate(ctx, t, in.Settings); err != nil {
			return nil, err
		}
	}
	var probe *engine.Probe
	if in.ResolveID != "" {
		// Take fails when the entry expired or another request took it.
		if probe, err = s.d.Resolves.Take(in.ResolveID); err != nil {
			return nil, fmt.Errorf("service: create task: %w", err)
		}
	}
	if err := s.insertTask(ctx, t); err != nil {
		_ = probe.Close() // the task was not created; nil-safe
		return nil, err
	}
	if probe != nil {
		if s.d.Runner != nil {
			s.d.Runner.AttachProbe(t.ID, probe)
		} else {
			_ = probe.Close() // no runner to hand it to; its data is on the task
		}
	}
	s.d.publishTask(events.TypeTaskCreated, t)
	if t.Status == domain.StatusQueued {
		s.d.Scheduler.Wake()
	}
	return t, nil
}

// withBrowserUsage tells what runs for the download when its settings turn the
// browser off.
func withBrowserUsage(ctx context.Context, st settings.Settings) context.Context {
	if st.BrowserUsage.OrElse(settings.BrowserAuto) != settings.BrowserNever {
		return ctx
	}
	return callctx.With(ctx, callctx.Caller{NoBrowser: true})
}

// applyPlugins lets the plugins turn a plain link into the one to download. A
// result that is not a valid source is ignored, and so is a name that is not
// a valid file name: a plugin can improve a download, not break it.
func (s *TaskService) applyPlugins(ctx context.Context, src domain.Source) (domain.PluginResolution, error) {
	none := domain.PluginResolution{Source: src}
	if s.d.Plugins == nil || (src.ResolverKind != "" && src.ResolverKind != domain.ResolverDirect) {
		return none, nil
	}
	found, ok := s.d.Plugins.Resolve(ctx, src)
	if !ok {
		return none, nil
	}
	if found.Failure != "" {
		return none, domain.InvalidArgumentCode("plugin.resolve_failed",
			map[string]string{"plugin": found.Plugin, "reason": found.Failure},
			"service: plugin %s: %s", found.Plugin, found.Failure)
	}
	if len(found.Links) > 0 {
		for i := range found.Links {
			if validateName(found.Links[i].Name) != nil {
				found.Links[i].Name = ""
			}
		}
		return found, nil
	}
	if err := found.Source.Validate(); err != nil {
		s.d.Logger.WarnContext(ctx, "ignoring a plugin's source", "error", err)
		return none, nil
	}
	if found.Name = strings.TrimSpace(found.Name); validateName(found.Name) != nil {
		found.Name = ""
	}
	return found, nil
}

// checkDuplicate refuses a task that repeats another one: the same link, the
// same expected checksum, or (known only for a resolved task) the same file
// name and size.
func (s *TaskService) checkDuplicate(ctx context.Context, t *domain.Task, task settings.Settings) error {
	q := storage.DuplicateQuery{URLs: []string{t.Source.CurrentURL, t.Source.OriginalURL}}
	if cs, ok := task.Checksum.Get(); ok {
		q.Checksum = cs.Expected
	}
	if t.Resource != nil {
		q.Name, q.Size = t.Name, t.Size
	}
	dup, err := s.d.Store.Tasks().FindDuplicate(ctx, q)
	if err != nil {
		return fmt.Errorf("service: create task: %w", err)
	}
	if dup != nil {
		return domain.ConflictCode("task.duplicate", map[string]string{"taskId": dup.ID, "name": dup.Name, "status": string(dup.Status)},
			"service: create task: duplicate of task %s (%q, %s); allow duplicates to add it anyway", dup.ID, dup.Name, dup.Status)
	}
	return nil
}

// buildTask builds a validated task; probe, when set, supplies the
// resolved resource and suggested name.
func (s *TaskService) buildTask(id string, p domain.NewTaskParams, probe *engine.Probe, dir string, paused bool) (*domain.Task, error) {
	now := s.d.now()
	t, err := domain.NewTask(id, now, p)
	if err != nil {
		return nil, fmt.Errorf("service: create task: %w", err)
	}
	t.Dir = dir
	if probe != nil {
		res := probe.Resource
		res.Files = slices.Clone(res.Files)
		t.Resource, t.Size = &res, res.Size
		if t.Name == "" {
			t.Name = cmpOr(strings.TrimSpace(probe.Suggested), "download")
		}
		if err := validateName(t.Name); err != nil {
			return nil, err
		}
		if err := t.Validate(); err != nil {
			return nil, fmt.Errorf("service: create task: %w", err)
		}
	}
	if paused {
		if err := t.TransitionTo(domain.StatusPaused, now); err != nil {
			return nil, fmt.Errorf("service: create task: %w", err)
		}
	}
	return t, nil
}

// insertTask persists a new task at the end of its queue.
func (s *TaskService) insertTask(ctx context.Context, t *domain.Task) error {
	return s.d.Store.WithTx(ctx, func(tx storage.Store) error { //nolint:wrapcheck // wrapped inside the transaction
		pos, err := tx.Tasks().NextPosition(ctx, t.QueueID)
		if err != nil {
			return fmt.Errorf("service: create task: %w", err)
		}
		t.Position = pos
		if err := tx.Tasks().Create(ctx, t); err != nil {
			return fmt.Errorf("service: create task: %w", err)
		}
		return nil
	})
}

// CreateBatch creates each task independently (one failure does not stop
// the others) and returns one result per input, in order.
func (s *TaskService) CreateBatch(ctx context.Context, in []CreateTaskInput) []BatchResult {
	out := make([]BatchResult, len(in))
	for i, item := range in {
		t, err := s.Create(ctx, item)
		out[i] = BatchResult{Task: t, Err: err}
	}
	return out
}

// Get returns a task or an error matching domain.ErrNotFound.
func (s *TaskService) Get(ctx context.Context, id string) (*domain.Task, error) {
	t, err := s.d.Store.Tasks().Get(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("service: get task: %w", err)
	}
	return t, nil
}

// List returns one page of tasks (see storage.TaskFilter). A malformed
// cursor matches domain.ErrInvalidArgument.
func (s *TaskService) List(ctx context.Context, f storage.TaskFilter) (storage.TaskPage, error) {
	if err := resolveQueueRef(ctx, s.d.Store, &f.QueueID); err != nil {
		return storage.TaskPage{}, err
	}
	page, err := s.d.Store.Tasks().List(ctx, f)
	if err != nil {
		return storage.TaskPage{}, fmt.Errorf("service: list tasks: %w", err)
	}
	return page, nil
}

// Update changes a task's name, directory, priority, labels and/or
// settings overrides (patched, validated at the task level). Name and Dir
// cannot change (domain.ErrConflict) while the task is active or has
// partial data, because the .part file path would change. A speed-limit
// change of a running task applies immediately.
func (s *TaskService) Update(ctx context.Context, id string, in UpdateTaskInput) (*domain.Task, error) {
	if in.Name != nil {
		if err := validateName(*in.Name); err != nil {
			return nil, err
		}
	}
	var dir string
	if in.Dir != nil {
		var err error
		if dir, err = cleanDir(*in.Dir); err != nil {
			return nil, err
		}
	}
	var t *domain.Task
	err := s.d.withTaskLock(ctx, id, func() error {
		return s.update(ctx, id, in, dir, &t)
	})
	if err != nil {
		return nil, err
	}
	if s.d.Limits != nil && in.SettingsPatch != nil && stoppable(t.Status) {
		s.d.Limits.SetTask(t.ID, t.Settings.SpeedLimit.Value())
	}
	s.d.publishTask(events.TypeTaskUpdated, t)
	if in.Priority != nil {
		s.d.Scheduler.Wake()
	}
	return t, nil
}

// update applies in to task id inside a transaction; the caller holds the
// task's lock. The updated task is stored in *out.
func (s *TaskService) update(ctx context.Context, id string, in UpdateTaskInput, dir string, out **domain.Task) error {
	return s.d.Store.WithTx(ctx, func(tx storage.Store) error { //nolint:wrapcheck // wrapped inside the transaction
		t, err := tx.Tasks().Get(ctx, id)
		if err != nil {
			return fmt.Errorf("service: update task: %w", err)
		}
		*out = t
		if (in.Name != nil && *in.Name != t.Name) || (in.Dir != nil && dir != t.Dir) {
			if t.Status.Active() || (t.Downloaded > 0 && t.Status != domain.StatusCompleted) {
				return domain.ConflictCode("task.locked", map[string]string{"taskId": id},
					"service: task %q: name and dir cannot change while it is active or has partial data", id)
			}
		}
		if in.Name != nil {
			t.Name = *in.Name
		}
		if in.Dir != nil {
			t.Dir = dir
		}
		if in.Priority != nil {
			t.Priority = *in.Priority
		}
		if in.Labels != nil {
			t.Labels = maps.Clone(*in.Labels)
			if len(t.Labels) == 0 {
				t.Labels = nil
			}
		}
		if len(in.LabelsSet) > 0 || len(in.LabelsRemove) > 0 {
			labels := maps.Clone(t.Labels)
			if labels == nil {
				labels = map[string]string{}
			}
			maps.Copy(labels, in.LabelsSet)
			for _, k := range in.LabelsRemove {
				delete(labels, k)
			}
			t.Labels = labels
			if len(t.Labels) == 0 {
				t.Labels = nil
			}
		}
		if in.Archived != nil && *in.Archived != t.Archived {
			if *in.Archived && t.Status != domain.StatusCompleted && t.Status != domain.StatusError {
				return domain.ConflictCode("task.invalid_state", map[string]string{"taskId": id, "status": string(t.Status), "operation": "archive"},
					"service: task %q: only a completed or failed task can be archived, not %s", id, t.Status)
			}
			t.Archived = *in.Archived
		}
		if in.SettingsPatch != nil {
			if t.Settings, err = patchSettings(t.Settings, in.SettingsPatch); err != nil {
				return err
			}
		}
		if err := t.Validate(); err != nil {
			return fmt.Errorf("service: update task: %w", err)
		}
		t.UpdatedAt = s.d.now()
		if err := tx.Tasks().Update(ctx, t); err != nil {
			return fmt.Errorf("service: update task: %w", err)
		}
		return nil
	})
}

// Move appends a task at the end of another queue and wakes the scheduler.
// Moving a task to its own queue is a no-op. An unknown task or queue
// matches domain.ErrNotFound.
func (s *TaskService) Move(ctx context.Context, id, queueID string) (*domain.Task, error) {
	if err := resolveQueueRef(ctx, s.d.Store, &queueID); err != nil {
		return nil, err
	}
	for range retryAttempts {
		var (
			t       *domain.Task
			moved   bool
			running bool
		)
		err := s.d.withTaskLock(ctx, id, func() error {
			return s.d.Store.WithTx(ctx, func(tx storage.Store) error { //nolint:wrapcheck // wrapped inside the transaction
				var err error
				if t, err = tx.Tasks().Get(ctx, id); err != nil {
					return fmt.Errorf("service: move task: %w", err)
				}
				if t.QueueID == queueID {
					return nil
				}
				// A running task counts against its queue's limits and gates:
				// it goes back to the queue first (below), then moves.
				if stoppable(t.Status) {
					running = true
					return nil
				}
				if _, err := tx.Queues().Get(ctx, queueID); err != nil {
					return fmt.Errorf("service: move task: %w", err)
				}
				pos, err := tx.Tasks().NextPosition(ctx, queueID)
				if err != nil {
					return fmt.Errorf("service: move task: %w", err)
				}
				t.QueueID, t.Position, t.UpdatedAt = queueID, pos, s.d.now()
				if err := tx.Tasks().Update(ctx, t); err != nil {
					return fmt.Errorf("service: move task: %w", err)
				}
				moved = true
				return nil
			})
		})
		if err != nil {
			return nil, err
		}
		if running {
			// Stop without holding the lock (the runner persists the final
			// state under it); the next iteration moves the requeued task.
			if err := stopTask(ctx, s.d, id, ErrRequeued); err != nil {
				return nil, err
			}
			continue
		}
		if moved {
			s.d.publishTask(events.TypeTaskUpdated, t)
			s.d.Scheduler.Wake()
		}
		return t, nil
	}
	return nil, domain.ConflictCode("task.state_changed", map[string]string{"taskId": id, "operation": "move"}, "service: move task %q: it was restarted while being stopped", id)
}

// Reorder moves a task to the 0-based index position among its queue's
// tasks ordered by position (clamped to the last index) and renumbers the
// queue's positions densely. Priority still orders admission first. A
// negative position matches domain.ErrInvalidArgument.
func (s *TaskService) Reorder(ctx context.Context, id string, position int) (*domain.Task, error) {
	if position < 0 {
		return nil, domain.InvalidArgument("service: reorder task %q: position must be >= 0", id)
	}
	// Renumbering rewrites the positions of the queue's other tasks too, so
	// all of them are locked (in ID order); the transaction re-reads them.
	t, err := s.d.Store.Tasks().Get(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("service: reorder task: %w", err)
	}
	tasks, err := queueTasks(ctx, s.d.Store, t.QueueID)
	if err != nil {
		return nil, err
	}
	ids := []string{id}
	for _, qt := range tasks {
		ids = append(ids, qt.ID)
	}
	var (
		target  *domain.Task
		changed []*domain.Task
	)
	err = s.d.withTaskLocks(ctx, ids, func() error {
		return s.reorder(ctx, id, position, &target, &changed)
	})
	if err != nil {
		return nil, err
	}
	for _, t := range changed {
		s.d.publishTask(events.TypeTaskUpdated, t)
	}
	if len(changed) > 0 {
		s.d.Scheduler.Wake()
	}
	return target, nil
}

// reorder renumbers task id's queue inside a transaction; the caller holds
// the locks of the queue's tasks. Tasks added to the queue after they were
// locked are renumbered too: only their position changes, and the
// transaction re-reads every row, so no update is lost.
func (s *TaskService) reorder(ctx context.Context, id string, position int, target **domain.Task, changed *[]*domain.Task) error {
	return s.d.Store.WithTx(ctx, func(tx storage.Store) error { //nolint:wrapcheck // wrapped inside the transaction
		t, err := tx.Tasks().Get(ctx, id)
		if err != nil {
			return fmt.Errorf("service: reorder task: %w", err)
		}
		tasks, err := queueTasks(ctx, tx, t.QueueID)
		if err != nil {
			return err
		}
		i := indexOfTask(tasks, id)
		if i < 0 {
			return domain.NotFound("task", id) // deleted concurrently
		}
		*target = tasks[i]
		now := s.d.now()
		for pos, qt := range moveTo(tasks, i, position) {
			if qt.Position == int64(pos) {
				continue
			}
			qt.Position, qt.UpdatedAt = int64(pos), now
			if err := tx.Tasks().Update(ctx, qt); err != nil {
				return fmt.Errorf("service: reorder task %q: %w", qt.ID, err)
			}
			*changed = append(*changed, qt)
		}
		return nil
	})
}

// retryAttempts bounds how often Pause and Delete re-evaluate a task that
// was running: after stopping it the decision is taken again on its fresh
// state, and a scheduler could in principle re-admit a requeued task in
// between.
const retryAttempts = 4

// Pause pauses each task independently. Queued, errored and awaiting_link
// tasks become paused at once; running and refreshing tasks are stopped
// through Scheduler.Stop(ErrPaused) and the runner persists them paused.
// Pausing a paused task is a no-op. Postprocessing and completed tasks
// cannot be paused (domain.ErrConflict). When Pause succeeds the task is
// paused: the decision is made under the task's lock on its current state,
// so a concurrent start by the scheduler cannot be lost.
func (s *TaskService) Pause(ctx context.Context, ids []string) []BatchResult {
	return s.each(ids, func(id string) (*domain.Task, error) { return s.pause(ctx, id) })
}

func (s *TaskService) pause(ctx context.Context, id string) (*domain.Task, error) {
	for range retryAttempts {
		var (
			t       *domain.Task
			running bool
		)
		err := s.d.withTaskLock(ctx, id, func() error {
			var err error
			if t, err = s.d.Store.Tasks().Get(ctx, id); err != nil {
				return fmt.Errorf("service: pause task: %w", err)
			}
			switch {
			case t.Status == domain.StatusPaused:
				return nil
			case stoppable(t.Status):
				running = true
				return nil
			default:
				t, err = s.transitionLocked(ctx, id, domain.StatusPaused, false)
				return err
			}
		})
		if err != nil {
			return nil, err
		}
		if !running {
			return t, nil
		}
		// Stop without holding the lock: the runner needs it to persist
		// the paused state. The next iteration checks the outcome.
		if err := stopTask(ctx, s.d, id, ErrPaused); err != nil {
			return nil, err
		}
	}
	return nil, domain.ConflictCode("task.state_changed", map[string]string{"taskId": id, "operation": "pause"}, "service: pause task %q: it was restarted while being stopped", id)
}

// Resume queues each paused or errored task again (retrying an errored
// task is a resume) and wakes the scheduler. Resuming a queued or active
// task is a no-op; completed and awaiting_link tasks cannot be resumed
// (domain.ErrConflict; use Restart for a completed task).
func (s *TaskService) Resume(ctx context.Context, ids []string) []BatchResult {
	return s.each(ids, func(id string) (*domain.Task, error) {
		var t *domain.Task
		err := s.d.withTaskLock(ctx, id, func() error {
			var err error
			if t, err = s.d.Store.Tasks().Get(ctx, id); err != nil {
				return fmt.Errorf("service: resume task: %w", err)
			}
			switch t.Status {
			case domain.StatusQueued, domain.StatusRunning, domain.StatusRefreshing, domain.StatusPostprocessing:
				return nil
			case domain.StatusPaused, domain.StatusError:
				t, err = s.transitionLocked(ctx, id, domain.StatusQueued, false, clearAutoRetry)
				return err
			default:
				return domain.ConflictCode("task.invalid_state", map[string]string{"taskId": id, "status": string(t.Status), "operation": "resume"}, "service: task %q: cannot resume a %s task", id, t.Status)
			}
		})
		if err != nil {
			return nil, err
		}
		return t, nil
	})
}

// Restart downloads a completed or errored task again from scratch: its
// segments, engine state and .part file are removed, Downloaded is reset
// and it is queued (the resolved resource is kept). The final file is never
// deleted: when it exists the restart fails with domain.ErrConflict. Other
// states return domain.ErrConflict.
func (s *TaskService) Restart(ctx context.Context, id string) (*domain.Task, error) {
	var out *domain.Task
	err := s.d.withTaskLock(ctx, id, func() error {
		t, err := s.d.Store.Tasks().Get(ctx, id)
		if err != nil {
			return fmt.Errorf("service: restart task: %w", err)
		}
		if t.Status != domain.StatusCompleted && t.Status != domain.StatusError {
			return domain.ConflictCode("task.invalid_state", map[string]string{"taskId": id, "status": string(t.Status), "operation": "restart"}, "service: task %q: only completed or failed tasks can be restarted, not %s", id, t.Status)
		}
		if final, _, ok := taskPaths(t); ok {
			exists, err := fileExists(final)
			if err != nil {
				return fmt.Errorf("service: restart task %q: %w", id, err)
			}
			if exists {
				return domain.ConflictCode("task.file_exists", map[string]string{"taskId": id, "path": final}, "service: task %q: file %q exists; delete or move it before restarting", id, final)
			}
			if err := removeWork(final); err != nil {
				return fmt.Errorf("service: restart task %q: %w", id, err)
			}
		}
		out, err = s.transitionLocked(ctx, id, domain.StatusQueued, true)
		return err
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// Delete removes each task independently. A running or refreshing task is
// first stopped through Scheduler.Stop(ErrRequeued). With opts.Files its
// .part and final file are removed from its download directory (a
// directory at the final path is left alone). The result carries the
// task's last state. The scheduler is woken afterwards.
func (s *TaskService) Delete(ctx context.Context, ids []string, opts DeleteOptions) []BatchResult {
	res := s.each(ids, func(id string) (*domain.Task, error) { return s.delete(ctx, id, opts) })
	s.d.Scheduler.Wake()
	return res
}

func (s *TaskService) delete(ctx context.Context, id string, opts DeleteOptions) (*domain.Task, error) {
	for range retryAttempts {
		var (
			t       *domain.Task
			running bool
		)
		err := s.d.withTaskLock(ctx, id, func() error {
			var err error
			if t, err = s.d.Store.Tasks().Get(ctx, id); err != nil {
				return fmt.Errorf("service: delete task: %w", err)
			}
			// A task that is post-processing is still held by its run: it is
			// stopped too, or its extract or program would go on against files
			// that are being removed (and recreate them). It cannot be paused,
			// but it can be deleted.
			if stoppable(t.Status) || t.Status == domain.StatusPostprocessing {
				running = true
				return nil
			}
			// The row goes first: when it cannot be deleted the task stays whole,
			// with its files, instead of a task without its files.
			if err := s.d.Store.Tasks().Delete(ctx, id); err != nil {
				return fmt.Errorf("service: delete task: %w", err)
			}
			if opts.Files {
				if err := s.removeFiles(ctx, t); err != nil {
					// The task is gone; the files are left, and the log says where.
					s.d.Logger.WarnContext(ctx, "files of a deleted task could not be removed", "task_id", id, "error", err)
				}
			}
			if s.d.Runner != nil {
				s.d.Runner.ReleaseProbe(id)
			}
			if s.d.Limits != nil {
				s.d.Limits.RemoveTask(id)
			}
			s.d.publishTask(events.TypeTaskDeleted, t)
			return nil
		})
		if err != nil {
			return nil, err
		}
		if !running {
			return t, nil
		}
		// Stop without holding the lock (the runner persists the final
		// state under it); the next iteration deletes the stopped task.
		if err := stopTask(ctx, s.d, id, ErrRequeued); err != nil {
			return nil, err
		}
	}
	return nil, domain.ConflictCode("task.state_changed", map[string]string{"taskId": id, "operation": "delete"}, "service: delete task %q: it was restarted while being stopped", id)
}

// removeFiles deletes a task's .part and final file. Only plain files and
// symlinks directly inside the task's directory are removed.
func (s *TaskService) removeFiles(ctx context.Context, t *domain.Task) error {
	final, _, ok := taskPaths(t)
	if !ok {
		return nil
	}
	// The work artifacts go first and are all tried: a failure on one must not
	// leave the others (a yt-dlp .part directory, an HLS segment directory).
	workErr := removeWork(final)
	if t.Resource != nil && len(t.Resource.Files) > 0 {
		// Unfinished files of a multi-file torrent carry .part.
		for _, f := range t.Resource.Files {
			rel := filepath.Join(filepath.FromSlash(f.Path), f.Name)
			if rel != "" && filepath.IsLocal(rel) {
				workErr = errors.Join(workErr, removeFile(filepath.Join(final, rel)+partSuffix))
			}
		}
	}
	if workErr != nil {
		s.d.Logger.WarnContext(ctx, "work files of a deleted task could not be removed", "task_id", t.ID, "error", workErr)
	}
	if err := removeFile(final); err != nil {
		if errors.Is(err, errIsDir) {
			// A multi-file torrent is a directory: its files go, one by one,
			// and the directories left empty. Anything else in it is not ours.
			if t.Resource != nil && len(t.Resource.Files) > 0 {
				return s.removeTreeFiles(ctx, t, final)
			}
			s.d.Logger.WarnContext(ctx, "not removing directory of deleted task", "task_id", t.ID, "path", final)
			return nil
		}
		return fmt.Errorf("service: delete task %q files: %w", t.ID, err)
	}
	return nil
}

// removeTreeFiles removes the files a multi-file task listed below root (its
// directory), then the directories that are empty afterwards, root included.
// Files that are not in the list, and directories that still hold something,
// stay.
func (s *TaskService) removeTreeFiles(ctx context.Context, t *domain.Task, root string) error {
	dirs := map[string]struct{}{root: {}}
	for _, f := range t.Resource.Files {
		rel := filepath.Join(filepath.FromSlash(f.Path), f.Name)
		if rel == "" || !filepath.IsLocal(rel) {
			continue
		}
		p := filepath.Join(root, rel)
		if err := removeFile(p); err != nil && !errors.Is(err, errIsDir) {
			return fmt.Errorf("service: delete task %q files: %w", t.ID, err)
		}
		for d := filepath.Dir(p); d != root && strings.HasPrefix(d, root); d = filepath.Dir(d) {
			dirs[d] = struct{}{}
		}
	}
	// Deepest first, so a parent is empty by the time it is tried.
	ordered := make([]string, 0, len(dirs))
	for d := range dirs {
		ordered = append(ordered, d)
	}
	slices.SortFunc(ordered, func(a, b string) int { return len(b) - len(a) })
	for _, d := range ordered {
		if err := os.Remove(d); err != nil && !errors.Is(err, fs.ErrNotExist) {
			s.d.Logger.DebugContext(ctx, "directory of deleted task not removed", "task_id", t.ID, "path", d, "error", err)
		}
	}
	return nil
}

// transitionLocked moves a task to status to inside a transaction that
// re-reads it, persists it and publishes a task.status event. With reset
// it also clears the task's download progress (segments, engine state,
// Downloaded). The caller holds the task's lock.
func (s *TaskService) transitionLocked(ctx context.Context, id string, to domain.TaskStatus, reset bool, edits ...func(*domain.Task)) (*domain.Task, error) {
	var (
		t    *domain.Task
		from domain.TaskStatus
	)
	err := s.d.Store.WithTx(ctx, func(tx storage.Store) error {
		var err error
		if t, err = tx.Tasks().Get(ctx, id); err != nil {
			return fmt.Errorf("service: task status: %w", err)
		}
		from = t.Status
		if err := t.TransitionTo(to, s.d.now()); err != nil {
			return fmt.Errorf("service: task status: %w", err)
		}
		for _, edit := range edits {
			edit(t)
		}
		if reset {
			if err := tx.Segments().Replace(ctx, id, nil); err != nil {
				return fmt.Errorf("service: reset task %q: %w", id, err)
			}
			if err := tx.EngineState().Delete(ctx, id); err != nil {
				return fmt.Errorf("service: reset task %q: %w", id, err)
			}
			t.Downloaded = 0
		}
		if err := tx.Tasks().Update(ctx, t); err != nil {
			return fmt.Errorf("service: task status: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err //nolint:wrapcheck // wrapped inside the transaction
	}
	s.d.publishStatus(t, from)
	if to == domain.StatusQueued {
		s.d.Scheduler.Wake()
	}
	return t, nil
}

// each runs fn for every id and collects the results in order.
func (s *TaskService) each(ids []string, fn func(id string) (*domain.Task, error)) []BatchResult {
	out := make([]BatchResult, len(ids))
	for i, id := range ids {
		t, err := fn(id)
		out[i] = BatchResult{ID: id, Task: t, Err: err}
	}
	return out
}

func indexOfTask(tasks []*domain.Task, id string) int {
	for i, t := range tasks {
		if t.ID == id {
			return i
		}
	}
	return -1
}

func cmpOr(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// validateName checks that a task name, when set, is a single path element
// so files are only ever created and deleted inside the task's directory.
func validateName(name string) error {
	if name == "" {
		return nil
	}
	if !isBaseName(name) {
		return domain.InvalidArgument("service: name %q must be a file name without directories", name)
	}
	return nil
}

// cleanDir validates and cleans a task directory: empty, or absolute.
func cleanDir(dir string) (string, error) {
	if dir == "" {
		return "", nil
	}
	if !filepath.IsAbs(dir) {
		return "", domain.InvalidArgument("service: dir %q must be an absolute path", dir)
	}
	return filepath.Clean(dir), nil
}

// clearAutoRetry forgets the automatic retries a task has used: a person who
// starts it again gets a fresh set.
func clearAutoRetry(t *domain.Task) { delete(t.Labels, domain.LabelAutoRetry) }

// StopSeeding ends the seeding of a torrent that has all its data: the task
// completes instead of serving the swarm until its ratio or time limit. A task
// that is not seeding matches domain.ErrConflict.
func (s *TaskService) StopSeeding(ctx context.Context, id string) (*domain.Task, error) {
	t, err := s.d.Store.Tasks().Get(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("service: stop seeding of task %q: %w", id, err)
	}
	notSeeding := domain.ConflictCode("task.not_seeding", map[string]string{"taskId": id, "status": string(t.Status)}, "service: task %q is not seeding", id)
	if t.Status != domain.StatusRunning || s.d.Runner == nil {
		return nil, notSeeding
	}
	dl, ok := s.d.Runner.Running(id)
	if !ok {
		return nil, notSeeding
	}
	stopper, ok := dl.(engine.SeedStopper)
	if !ok || !stopper.StopSeeding() {
		return nil, notSeeding
	}
	return t, nil
}
