package registry

import (
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/AndersonMonteiro/cursus/internal/apierror"
	"github.com/AndersonMonteiro/cursus/internal/audit"
	"github.com/AndersonMonteiro/cursus/internal/lifecycle"
	"github.com/AndersonMonteiro/cursus/internal/spec"
)

func (r *Registry) putThreatModel(w http.ResponseWriter, req *http.Request) {
	r.reviseDocument(w, req, kindThreatModel, actionThreatModelRevised, func(s *spec.Spec, data []byte) (string, error) {
		tm, err := spec.DecodeThreatModel(data)
		if err != nil {
			return "", documentRefused(apierror.CodeInvalidThreatModel, "the threat model does not conform to the format", err)
		}
		if err := spec.CheckCoverage(s, tm); err != nil {
			return "", documentRefused(apierror.CodeInvalidThreatModel, "the threat model does not cover the spec", err)
		}
		return tm.Digest()
	})
}

func (r *Registry) putDesignRecord(w http.ResponseWriter, req *http.Request) {
	r.reviseDocument(w, req, kindDesignRecord, actionDesignRecordRevised, func(_ *spec.Spec, data []byte) (string, error) {
		dr, err := spec.DecodeDesignRecord(data)
		if err != nil {
			return "", documentRefused(apierror.CodeInvalidDesignRecord, "the design record does not conform to the format", err)
		}
		return dr.Digest()
	})
}

// reviseDocument stores the body as the next revision of one document of the
// version, unless its digest equals the current one. digestOf checks the
// document against the stored spec and returns its digest.
func (r *Registry) reviseDocument(w http.ResponseWriter, req *http.Request, kind, action string,
	digestOf func(*spec.Spec, []byte) (string, error)) {
	c, err := claims(req)
	if err != nil {
		r.fail(w, req, err)
		return
	}
	var body json.RawMessage
	if err := readJSON(w, req, &body); err != nil {
		r.fail(w, req, err)
		return
	}
	agent, hash := req.PathValue("agent"), req.PathValue("hash")

	var current versionRow
	err = r.inTx(req.Context(), func(tx pgx.Tx) error {
		v, found, err := loadVersion(req.Context(), tx, c.Tenant, agent, hash)
		if err != nil {
			return err
		}
		if !found {
			return notFound("version")
		}
		if v.State == lifecycle.StateRetired {
			return refuse(http.StatusConflict, apierror.CodeVersionRetired, "a retired version is not revised")
		}
		stored, err := spec.Decode(v.Spec)
		if err != nil {
			return fmt.Errorf("stored spec of %s: %w", hash, err)
		}
		digest, err := digestOf(stored, body)
		if err != nil {
			return err
		}

		previous := v.ThreatModel
		if kind == kindDesignRecord {
			previous = v.DesignRecord
		}
		if digest == previous.Digest {
			current = v
			return errNoWrite
		}
		at := r.now().UTC()
		if err := insertDocument(req.Context(), tx, c.Tenant, agent, hash, kind, previous.Revision+1, digest, &previous.Digest, body, at, c.Subject); err != nil {
			return err
		}
		if _, err := r.audit.Append(req.Context(), tx, audit.Entry{
			Tenant:  c.Tenant,
			Actor:   c.Subject,
			Action:  action,
			Refs:    map[string]string{"agent": agent, "version": hash},
			Digests: map[string]string{kind: digest, kind + "_previous": previous.Digest},
		}); err != nil {
			return fmt.Errorf("record the revision: %w", err)
		}
		current, found, err = loadVersion(req.Context(), tx, c.Tenant, agent, hash)
		if err == nil && !found {
			err = fmt.Errorf("version %s is missing after its revision", hash)
		}
		return err
	})
	if err != nil {
		r.fail(w, req, err)
		return
	}
	writeJSON(w, http.StatusOK, toVersionResponse(current, true))
}
