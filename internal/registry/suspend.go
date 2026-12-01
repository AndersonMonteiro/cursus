package registry

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/AndersonMonteiro/cursus/internal/apierror"
	"github.com/AndersonMonteiro/cursus/internal/audit"
	"github.com/AndersonMonteiro/cursus/internal/lifecycle"
)

type suspendRequest struct {
	Reason string `json:"reason"`
}

func (r *Registry) suspendVersion(w http.ResponseWriter, req *http.Request) {
	c, err := claims(req)
	if err != nil {
		r.fail(w, req, err)
		return
	}
	var body suspendRequest
	if err := readJSON(w, req, &body); err != nil {
		r.fail(w, req, err)
		return
	}
	if strings.TrimSpace(body.Reason) == "" {
		refuse(http.StatusBadRequest, apierror.CodeInvalidBody, "a suspension states its reason").write(w)
		return
	}
	agent, hash := req.PathValue("agent"), req.PathValue("hash")

	var suspended versionRow
	err = r.inTx(req.Context(), func(tx pgx.Tx) error {
		v, found, err := loadVersion(req.Context(), tx, c.Tenant, agent, hash)
		if err != nil {
			return err
		}
		if !found {
			return notFound("version")
		}
		actor := lifecycle.Subject{ID: c.Subject, Roles: c.Roles}
		if d := lifecycle.Transition(v.State, lifecycle.StateSuspended, actor); !d.Allowed {
			return refuse(http.StatusConflict, apierror.CodeInvalidTransition, d.Refusal)
		}
		from := v.State
		if err := insertTransition(req.Context(), tx, c.Tenant, agent, hash, v.Seq+1, &from, lifecycle.StateSuspended,
			actor.Name(), &body.Reason, r.now().UTC()); err != nil {
			return err
		}
		if _, err := r.audit.Append(req.Context(), tx, audit.Entry{
			Tenant:  c.Tenant,
			Actor:   c.Subject,
			Action:  actionSuspended,
			Refs:    map[string]string{"agent": agent, "version": hash},
			Digests: map[string]string{"spec": hash},
		}); err != nil {
			return fmt.Errorf("record the suspension: %w", err)
		}
		suspended, found, err = loadVersion(req.Context(), tx, c.Tenant, agent, hash)
		if err == nil && !found {
			err = fmt.Errorf("version %s is missing after its suspension", hash)
		}
		return err
	})
	if err != nil {
		r.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, toVersionResponse(suspended, true))
}
