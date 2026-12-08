package registry

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/AndersonMonteiro/cursus/internal/apierror"
	"github.com/AndersonMonteiro/cursus/internal/audit"
	"github.com/AndersonMonteiro/cursus/internal/auth"
	"github.com/AndersonMonteiro/cursus/internal/lifecycle"
	"github.com/AndersonMonteiro/cursus/internal/spec"
)

var changeReasons = []string{"spec_change", "model_retired", "tool_contract_changed"}

type createRequest struct {
	Spec         json.RawMessage `json:"spec"`
	ThreatModel  json.RawMessage `json:"threat_model"`
	DesignRecord json.RawMessage `json:"design_record"`
	Supersedes   *string         `json:"supersedes"`
	ChangeReason *string         `json:"change_reason"`
}

// checked is a request whose spec and documents passed every check that
// needs no database.
type checked struct {
	spec             *spec.Spec
	specJSON         []byte
	hash             string
	legs             spec.Legs
	threatModel      json.RawMessage
	threatDigest     string
	designRecord     json.RawMessage
	designDigest     string
	documentsChecked bool
}

func (r *Registry) createVersion(w http.ResponseWriter, req *http.Request) {
	c, err := claims(req)
	if err != nil {
		r.fail(w, req, err)
		return
	}
	var body createRequest
	if err := readJSON(w, req, &body); err != nil {
		r.fail(w, req, err)
		return
	}
	var dryRun bool
	switch value := req.URL.Query().Get("dry_run"); value {
	case "":
	case "true":
		dryRun = true
	default:
		refuse(http.StatusBadRequest, apierror.CodeInvalidBody, "dry_run is true or absent, not "+strconv.Quote(value)).write(w)
		return
	}

	ch, err := r.check(req.PathValue("agent"), body, !dryRun)
	if err != nil {
		r.fail(w, req, err)
		return
	}
	if dryRun {
		writeJSON(w, http.StatusOK, dryRunResponse{Hash: ch.hash, Legs: toLegsResponse(ch.legs), DocumentsChecked: ch.documentsChecked})
		return
	}

	var created versionRow
	status := http.StatusCreated
	err = r.inTx(req.Context(), func(tx pgx.Tx) error {
		// The agent is read before the version: a request that finds the
		// agent then also finds the version committed with it (ADR-0006).
		_, agentExists, err := loadAgent(req.Context(), tx, c.Tenant, ch.spec.Name)
		if err != nil {
			return err
		}
		existing, found, err := loadVersion(req.Context(), tx, c.Tenant, ch.spec.Name, ch.hash)
		if err != nil {
			return err
		}
		if found {
			if err := sameCreation(existing, ch, body); err != nil {
				return err
			}
			created, status = existing, http.StatusOK
			return errNoWrite
		}
		created, err = r.insertVersion(req.Context(), tx, c, ch, body, agentExists)
		return err
	})
	if err != nil {
		r.fail(w, req, err)
		return
	}
	writeJSON(w, status, toVersionResponse(created, true))
}

// check runs what creation checks before touching the database: the body
// fields, the spec, its name against the path, and, when present or
// required, the two documents and their coverage.
func (r *Registry) check(agent string, body createRequest, requireDocuments bool) (*checked, error) {
	if body.Spec == nil {
		return nil, refuse(http.StatusBadRequest, apierror.CodeInvalidBody, "spec is required")
	}
	if body.ChangeReason != nil && !slices.Contains(changeReasons, *body.ChangeReason) {
		return nil, refuse(http.StatusBadRequest, apierror.CodeInvalidBody,
			"change_reason is one of "+strings.Join(changeReasons, ", "))
	}
	if requireDocuments {
		for name, doc := range map[string]json.RawMessage{"threat_model": body.ThreatModel, "design_record": body.DesignRecord} {
			if doc == nil {
				return nil, refuse(http.StatusBadRequest, apierror.CodeInvalidBody, name+" is required")
			}
		}
	}

	s, err := spec.Decode(body.Spec)
	if err != nil {
		return nil, documentRefused(apierror.CodeInvalidSpec, "the spec does not conform to the format", err)
	}
	result, err := r.validator.Validate(s)
	if err != nil {
		return nil, documentRefused(apierror.CodeInvalidSpec, "the spec was refused by validation", err)
	}
	if s.Name != agent {
		return nil, refuse(http.StatusUnprocessableEntity, apierror.CodeNameMismatch,
			fmt.Sprintf("the spec names the agent %q and the path names %q", s.Name, agent))
	}
	hash, err := s.Hash()
	if err != nil {
		return nil, err
	}
	specJSON, err := json.Marshal(s)
	if err != nil {
		return nil, err
	}
	ch := &checked{spec: s, specJSON: specJSON, hash: hash, legs: result.Legs}

	if body.ThreatModel == nil && body.DesignRecord == nil {
		return ch, nil
	}
	if body.ThreatModel == nil || body.DesignRecord == nil {
		return nil, refuse(http.StatusBadRequest, apierror.CodeInvalidBody,
			"threat_model and design_record are checked together; send both or neither")
	}
	tm, err := spec.DecodeThreatModel(body.ThreatModel)
	if err != nil {
		return nil, documentRefused(apierror.CodeInvalidThreatModel, "the threat model does not conform to the format", err)
	}
	if err := spec.CheckCoverage(s, tm); err != nil {
		return nil, documentRefused(apierror.CodeInvalidThreatModel, "the threat model does not cover the spec", err)
	}
	dr, err := spec.DecodeDesignRecord(body.DesignRecord)
	if err != nil {
		return nil, documentRefused(apierror.CodeInvalidDesignRecord, "the design record does not conform to the format", err)
	}
	if ch.threatDigest, err = tm.Digest(); err != nil {
		return nil, err
	}
	if ch.designDigest, err = dr.Digest(); err != nil {
		return nil, err
	}
	ch.threatModel, ch.designRecord, ch.documentsChecked = body.ThreatModel, body.DesignRecord, true
	return ch, nil
}

// sameCreation decides whether a request that names an existing version is
// a repetition of it, which answers 200, or a different request, refused.
func sameCreation(existing versionRow, ch *checked, body createRequest) error {
	var differences []string
	if existing.ThreatModel.Digest != ch.threatDigest {
		differences = append(differences, "the threat model differs from the current one; revise it with PUT .../threat-model")
	}
	if existing.DesignRecord.Digest != ch.designDigest {
		differences = append(differences, "the design record differs from the current one; revise it with PUT .../design-record")
	}
	if !equalOptional(existing.Supersedes, body.Supersedes) {
		differences = append(differences, "supersedes differs from the one recorded")
	}
	if !equalOptional(existing.ChangeReason, body.ChangeReason) {
		differences = append(differences, "change_reason differs from the one recorded")
	}
	if len(differences) == 0 {
		return nil
	}
	return refuse(http.StatusConflict, apierror.CodeConflict,
		"version "+existing.Hash+" already exists: "+strings.Join(differences, "; "))
}

func equalOptional(a, b *string) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

// insertVersion writes the agent when this is its first version, the
// version, its documents, its first transition, and the audit entry, all in
// tx. agentExists is whether tx found the agent.
func (r *Registry) insertVersion(ctx context.Context, tx pgx.Tx, c auth.Claims, ch *checked, body createRequest, agentExists bool) (versionRow, error) {
	agent := ch.spec.Name
	switch {
	case !agentExists && (body.Supersedes != nil || body.ChangeReason != nil):
		return versionRow{}, refuse(http.StatusUnprocessableEntity, apierror.CodeInvalidSupersedes,
			"the first version of an agent carries neither supersedes nor change_reason")
	case agentExists && (body.Supersedes == nil || body.ChangeReason == nil):
		return versionRow{}, refuse(http.StatusUnprocessableEntity, apierror.CodeInvalidSupersedes,
			"a later version of an agent carries both supersedes and change_reason")
	case agentExists:
		found, err := versionExists(ctx, tx, c.Tenant, agent, *body.Supersedes)
		if err != nil {
			return versionRow{}, err
		}
		if !found {
			return versionRow{}, refuse(http.StatusUnprocessableEntity, apierror.CodeInvalidSupersedes,
				"supersedes names no version of this agent")
		}
	}

	at := r.now().UTC()
	actor := lifecycle.Subject{ID: c.Subject, Roles: c.Roles}
	if d := lifecycle.Transition(lifecycle.StateNone, lifecycle.StateDraft, actor); !d.Allowed {
		return versionRow{}, refuse(http.StatusForbidden, apierror.CodeForbidden, d.Refusal)
	}

	if !agentExists {
		if _, err := tx.Exec(ctx, `INSERT INTO control.agents (tenant, name, created_at, created_by) VALUES ($1, $2, $3, $4)`,
			c.Tenant, agent, at, c.Subject); err != nil {
			return versionRow{}, err
		}
	}
	if _, err := tx.Exec(ctx,
		`INSERT INTO control.versions (tenant, agent, hash, spec, created_at, created_by, supersedes, change_reason)
		 VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`,
		c.Tenant, agent, ch.hash, ch.specJSON, at, c.Subject, body.Supersedes, body.ChangeReason); err != nil {
		return versionRow{}, err
	}
	if err := insertDocument(ctx, tx, c.Tenant, agent, ch.hash, kindThreatModel, 1, ch.threatDigest, nil, ch.threatModel, at, c.Subject); err != nil {
		return versionRow{}, err
	}
	if err := insertDocument(ctx, tx, c.Tenant, agent, ch.hash, kindDesignRecord, 1, ch.designDigest, nil, ch.designRecord, at, c.Subject); err != nil {
		return versionRow{}, err
	}
	if err := insertTransition(ctx, tx, c.Tenant, agent, ch.hash, 1, nil, lifecycle.StateDraft, c.Subject, nil, at); err != nil {
		return versionRow{}, err
	}

	refs := map[string]string{"agent": agent, "version": ch.hash}
	if body.Supersedes != nil {
		refs["supersedes"] = *body.Supersedes
	}
	if _, err := r.audit.Append(ctx, tx, audit.Entry{
		Tenant:  c.Tenant,
		Actor:   c.Subject,
		Action:  actionCreated,
		Refs:    refs,
		Digests: map[string]string{"spec": ch.hash, kindThreatModel: ch.threatDigest, kindDesignRecord: ch.designDigest},
	}); err != nil {
		return versionRow{}, fmt.Errorf("record the creation: %w", err)
	}

	v, found, err := loadVersion(ctx, tx, c.Tenant, agent, ch.hash)
	if err == nil && !found {
		err = fmt.Errorf("version %s is missing after its insert", ch.hash)
	}
	return v, err
}
