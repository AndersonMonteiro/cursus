package run

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/AndersonMonteiro/cursus/internal/apierror"
	"github.com/AndersonMonteiro/cursus/internal/audit"
	"github.com/AndersonMonteiro/cursus/internal/auth"
	"github.com/AndersonMonteiro/cursus/internal/lifecycle"
	"github.com/AndersonMonteiro/cursus/internal/spec"
)

// Starter starts the workflow of a run that is recorded. Starting one run
// twice starts one workflow. It is an interface for tests only (ADR-0009).
type Starter interface {
	Start(ctx context.Context, tenant, run string) error
}

// DefaultStartTimeout bounds the start of a workflow, which a client of an
// engine that is down would otherwise retry for as long as the request lives.
const DefaultStartTimeout = 5 * time.Second

type API struct {
	store        *Store
	starter      Starter
	startTimeout time.Duration
}

func NewAPI(store *Store, starter Starter, startTimeout time.Duration) *API {
	return &API{store: store, starter: starter, startTimeout: startTimeout}
}

// Routes registers the endpoints on a mux that already authenticates.
func (a *API) Routes(mux *http.ServeMux) {
	clientService := auth.RequireRole(auth.RoleClientService)

	mux.Handle("POST /v1/agents/{agent}/versions/{hash}/runs", clientService(http.HandlerFunc(a.start)))
	mux.HandleFunc("GET /v1/agents/{agent}/versions/{hash}/runs", a.list)
	mux.HandleFunc("GET /v1/runs/{run}", a.get)
}

type startRequest struct {
	Input   json.RawMessage `json:"input"`
	EndUser json.RawMessage `json:"end_user"`
}

func (b *startRequest) check() error {
	if len(b.Input) == 0 || bytes.Equal(b.Input, []byte("null")) {
		return refuse(http.StatusBadRequest, apierror.CodeInvalidBody, "input is required")
	}
	if len(b.EndUser) == 0 {
		b.EndUser = json.RawMessage(`{}`)
		return nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(b.EndUser, &object); err != nil || object == nil {
		return refuse(http.StatusBadRequest, apierror.CodeInvalidBody, "end_user is an object of claims")
	}
	return nil
}

func (a *API) start(w http.ResponseWriter, req *http.Request) {
	s := a.store
	c, err := claims(req)
	if err != nil {
		s.fail(w, req, err)
		return
	}
	var body startRequest
	if err := readJSON(w, req, &body); err != nil {
		s.fail(w, req, err)
		return
	}
	if err := body.check(); err != nil {
		s.fail(w, req, err)
		return
	}
	agent, hash := req.PathValue("agent"), req.PathValue("hash")

	r := runRow{
		ID: uuid.NewString(), Agent: agent, Hash: hash,
		Shape: shapeTask, Kind: kindEvaluation, Source: sourceAPI,
		StartedBy: c.Subject, CreatedAt: s.storedTime(),
		State: StateAccepted, Seq: 1,
	}
	err = s.inTx(req.Context(), func(tx pgx.Tx) error {
		v, found, err := loadVersion(req.Context(), tx, c.Tenant, agent, hash)
		if err != nil {
			return err
		}
		if !found {
			return notFound("version")
		}
		if v.State != string(lifecycle.StateDraft) && v.State != string(lifecycle.StateActive) {
			return refuse(http.StatusConflict, apierror.CodeVersionNotRunnable,
				"a version in "+v.State+" starts no run")
		}
		stored, err := spec.Decode(v.Spec)
		if err != nil {
			return fmt.Errorf("stored spec of %s: %w", hash, err)
		}
		if stored.Run.Shape != shapeTask {
			return refuse(http.StatusUnprocessableEntity, apierror.CodeUnsupportedShape,
				"a run of shape "+stored.Run.Shape+" cannot be started yet")
		}
		return s.insertRun(req.Context(), tx, c, r, body)
	})
	if err != nil {
		s.fail(w, req, err)
		return
	}

	startCtx, cancel := context.WithTimeout(req.Context(), a.startTimeout)
	defer cancel()
	if err := a.starter.Start(startCtx, c.Tenant, r.ID); err != nil {
		s.logger.ErrorContext(req.Context(), "the workflow of a run could not be started", "run", r.ID, "error", err.Error())
		// The request may be gone by now, and the run still has to be recorded as failed.
		recordCtx, cancel := context.WithTimeout(context.WithoutCancel(req.Context()), a.startTimeout)
		defer cancel()
		failed, err := s.recordNotStarted(recordCtx, c.Tenant, r)
		if err != nil {
			s.fail(w, req, err)
			return
		}
		if failed {
			refuse(http.StatusServiceUnavailable, apierror.CodeRunNotStarted,
				"the run "+r.ID+" was recorded and could not be started").write(w)
			return
		}
	}
	writeJSON(w, http.StatusAccepted, toResponse(r))
}

func (s *Store) insertRun(ctx context.Context, tx pgx.Tx, c auth.Claims, r runRow, body startRequest) error {
	inputDigest, endUserDigest, err := insertRunRow(ctx, tx, c.Tenant, r, body.Input, body.EndUser)
	if err != nil {
		return err
	}
	if _, err := insertTransition(ctx, tx, c.Tenant, r.ID, 1, nil, StateAccepted, nil, c.Subject, r.CreatedAt); err != nil {
		return err
	}
	_, err = s.audit.Append(ctx, tx, audit.Entry{
		Tenant:  c.Tenant,
		Actor:   c.Subject,
		Action:  actionStarted,
		Refs:    map[string]string{"agent": r.Agent, "version": r.Hash, "run": r.ID},
		Digests: map[string]string{"spec": r.Hash, "input": inputDigest, "end_user": endUserDigest},
	})
	if err != nil {
		return fmt.Errorf("record the start of the run: %w", err)
	}
	return nil
}

// insertRunRow writes the run and its two pieces of content. The digests of
// the row are the ones of the audit entry, and each needs the salt of its
// content, so they are computed before the row that the content refers to.
func insertRunRow(ctx context.Context, q querier, tenant string, r runRow, input, endUser []byte) (string, string, error) {
	inputSalt, err := newSalt()
	if err != nil {
		return "", "", err
	}
	endUserSalt, err := newSalt()
	if err != nil {
		return "", "", err
	}
	inputDigest, endUserDigest := contentDigest(inputSalt, input), contentDigest(endUserSalt, endUser)
	_, err = q.Exec(ctx, `INSERT INTO control.runs (tenant, id, agent, hash, shape, kind, source, parent_run,
			delegation_depth, started_by, input_digest, end_user_digest, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
		tenant, r.ID, r.Agent, r.Hash, r.Shape, r.Kind, r.Source, r.ParentRun, r.Depth, r.StartedBy,
		inputDigest, endUserDigest, r.CreatedAt)
	if err != nil {
		return "", "", fmt.Errorf("store the run: %w", err)
	}
	_, err = q.Exec(ctx, `INSERT INTO control.run_content (tenant, run, kind, ordinal, salt, content)
		VALUES ($1, $2, $3, 0, $4, $5), ($1, $2, $6, 0, $7, $8)`,
		tenant, r.ID, contentInput, inputSalt, input, contentEndUser, endUserSalt, endUser)
	if err != nil {
		return "", "", fmt.Errorf("store the content of the run: %w", err)
	}
	return inputDigest, endUserDigest, nil
}

// recordNotStarted moves the run from accepted to failed. It reports false
// when the run is no longer accepted: a start that answered with an error
// may have reached the engine, and the workflow then owns the run.
func (s *Store) recordNotStarted(ctx context.Context, tenant string, r runRow) (bool, error) {
	reason := ReasonNotStarted
	failed := false
	err := s.inTx(ctx, func(tx pgx.Tx) error {
		current, found, err := loadRun(ctx, tx, tenant, r.ID)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("the run %s is not stored", r.ID)
		}
		failed, err = s.transition(ctx, tx, tenant, current, StateAccepted, StateFailed, &reason,
			endEntry(tenant, current, StateFailed, &reason, nil))
		if err == nil && !failed {
			return errNoWrite
		}
		return err
	})
	return failed, err
}

type runResponse struct {
	Run             string    `json:"run"`
	Agent           string    `json:"agent"`
	Version         string    `json:"version"`
	Shape           string    `json:"shape"`
	Kind            string    `json:"kind"`
	Source          string    `json:"source"`
	ParentRun       *string   `json:"parent_run"`
	DelegationDepth int32     `json:"delegation_depth"`
	StartedBy       string    `json:"started_by"`
	CreatedAt       time.Time `json:"created_at"`
	State           string    `json:"state"`
	Reason          *string   `json:"reason"`
}

func toResponse(r runRow) runResponse {
	return runResponse{
		Run: r.ID, Agent: r.Agent, Version: r.Hash, Shape: r.Shape, Kind: r.Kind, Source: r.Source,
		ParentRun: r.ParentRun, DelegationDepth: r.Depth, StartedBy: r.StartedBy, CreatedAt: r.CreatedAt.UTC(),
		State: r.State, Reason: r.Reason,
	}
}

type usageResponse struct {
	ModelCalls          int64 `json:"model_calls"`
	InputTokens         int64 `json:"input_tokens"`
	OutputTokens        int64 `json:"output_tokens"`
	CacheCreationTokens int64 `json:"cache_creation_tokens"`
	CacheReadTokens     int64 `json:"cache_read_tokens"`
}

type costResponse struct {
	Micros   int64   `json:"micros"`
	Currency *string `json:"currency"`
}

type resourceResponse struct {
	Type string `json:"type"`
	Ref  string `json:"ref"`
}

type stepResponse struct {
	Step       int32              `json:"step"`
	Kind       string             `json:"kind"`
	Outcome    string             `json:"outcome"`
	Reason     *string            `json:"reason"`
	StartedAt  time.Time          `json:"started_at"`
	EndedAt    time.Time          `json:"ended_at"`
	Tool       *string            `json:"tool,omitempty"`
	ToolType   *string            `json:"tool_type,omitempty"`
	Effect     *string            `json:"effect,omitempty"`
	BindingSet *string            `json:"binding_set,omitempty"`
	Host       *string            `json:"host,omitempty"`
	Resources  []resourceResponse `json:"resources,omitempty"`
}

type detailResponse struct {
	runResponse
	Result *string        `json:"result"`
	Usage  usageResponse  `json:"usage"`
	Cost   costResponse   `json:"cost"`
	Steps  []stepResponse `json:"steps"`
}

func (a *API) get(w http.ResponseWriter, req *http.Request) {
	s := a.store
	c, err := claims(req)
	if err != nil {
		s.fail(w, req, err)
		return
	}
	ctx := req.Context()
	r, found, err := loadRun(ctx, s.pool, c.Tenant, req.PathValue("run"))
	if err != nil {
		s.fail(w, req, err)
		return
	}
	if !found {
		notFound("run").write(w)
		return
	}
	out := detailResponse{runResponse: toResponse(r)}
	if result, found, err := loadContent(ctx, s.pool, c.Tenant, r.ID, contentResult, 0); err != nil {
		s.fail(w, req, err)
		return
	} else if found {
		text := string(result)
		out.Result = &text
	}
	if out.Usage, out.Cost, err = loadUsage(ctx, s.pool, c.Tenant, r.ID); err != nil {
		s.fail(w, req, err)
		return
	}
	if out.Steps, err = loadSteps(ctx, s.pool, c.Tenant, r.ID); err != nil {
		s.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (a *API) list(w http.ResponseWriter, req *http.Request) {
	s := a.store
	c, err := claims(req)
	if err != nil {
		s.fail(w, req, err)
		return
	}
	agent, hash := req.PathValue("agent"), req.PathValue("hash")
	if _, found, err := loadVersion(req.Context(), s.pool, c.Tenant, agent, hash); err != nil {
		s.fail(w, req, err)
		return
	} else if !found {
		notFound("version").write(w)
		return
	}
	runs, err := listRuns(req.Context(), s.pool, c.Tenant, agent, hash)
	if err != nil {
		s.fail(w, req, err)
		return
	}
	out := make([]runResponse, 0, len(runs))
	for _, r := range runs {
		out = append(out, toResponse(r))
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": out})
}

func loadUsage(ctx context.Context, q querier, tenant, run string) (usageResponse, costResponse, error) {
	var u usageResponse
	var c costResponse
	err := q.QueryRow(ctx, `
		SELECT count(*), coalesce(sum(input_tokens), 0), coalesce(sum(output_tokens), 0),
		       coalesce(sum(cache_creation_tokens), 0), coalesce(sum(cache_read_tokens), 0),
		       coalesce(sum(cost_micros), 0), min(currency)
		  FROM control.run_model_calls WHERE tenant = $1 AND run = $2`, tenant, run).
		Scan(&u.ModelCalls, &u.InputTokens, &u.OutputTokens, &u.CacheCreationTokens, &u.CacheReadTokens, &c.Micros, &c.Currency)
	if err != nil {
		return usageResponse{}, costResponse{}, fmt.Errorf("read the usage of the run: %w", err)
	}
	return u, c, nil
}

func loadSteps(ctx context.Context, q querier, tenant, run string) ([]stepResponse, error) {
	rows, err := q.Query(ctx, `
		SELECT step, kind, outcome, reason, started_at, ended_at, tool, tool_type, effect, binding_set, host
		  FROM control.run_steps WHERE tenant = $1 AND run = $2 ORDER BY step`, tenant, run)
	if err != nil {
		return nil, fmt.Errorf("read the steps of the run: %w", err)
	}
	steps, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (stepResponse, error) {
		var st stepResponse
		err := row.Scan(&st.Step, &st.Kind, &st.Outcome, &st.Reason, &st.StartedAt, &st.EndedAt,
			&st.Tool, &st.ToolType, &st.Effect, &st.BindingSet, &st.Host)
		st.StartedAt, st.EndedAt = st.StartedAt.UTC(), st.EndedAt.UTC()
		return st, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the steps of the run: %w", err)
	}

	rows, err = q.Query(ctx, `
		SELECT step, resource_type, resource_ref
		  FROM control.run_step_resources WHERE tenant = $1 AND run = $2 ORDER BY step, position`, tenant, run)
	if err != nil {
		return nil, fmt.Errorf("read the resources of the run: %w", err)
	}
	byStep := map[int32][]resourceResponse{}
	var step int32
	var res resourceResponse
	_, err = pgx.ForEachRow(rows, []any{&step, &res.Type, &res.Ref}, func() error {
		byStep[step] = append(byStep[step], res)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read the resources of the run: %w", err)
	}
	for i := range steps {
		steps[i].Resources = byStep[steps[i].Step]
	}
	return steps, nil
}
