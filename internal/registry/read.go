package registry

import (
	"net/http"

	"github.com/AndersonMonteiro/cursus/internal/spec"
)

func (r *Registry) schema(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(spec.SchemaJSON())
}

func (r *Registry) listAgents(w http.ResponseWriter, req *http.Request) {
	c, err := claims(req)
	if err != nil {
		r.fail(w, req, err)
		return
	}
	rows, err := listAgentRows(req.Context(), r.pool, c.Tenant)
	if err != nil {
		r.fail(w, req, err)
		return
	}
	out := make([]agentResponse, len(rows))
	for i, a := range rows {
		out[i] = toAgentResponse(a)
	}
	writeJSON(w, http.StatusOK, map[string]any{"agents": out})
}

func (r *Registry) getAgent(w http.ResponseWriter, req *http.Request) {
	c, err := claims(req)
	if err != nil {
		r.fail(w, req, err)
		return
	}
	a, found, err := loadAgent(req.Context(), r.pool, c.Tenant, req.PathValue("agent"))
	if err != nil {
		r.fail(w, req, err)
		return
	}
	if !found {
		notFound("agent").write(w)
		return
	}
	writeJSON(w, http.StatusOK, toAgentResponse(a))
}

func (r *Registry) listVersions(w http.ResponseWriter, req *http.Request) {
	c, err := claims(req)
	if err != nil {
		r.fail(w, req, err)
		return
	}
	agent := req.PathValue("agent")
	if _, found, err := loadAgent(req.Context(), r.pool, c.Tenant, agent); err != nil {
		r.fail(w, req, err)
		return
	} else if !found {
		notFound("agent").write(w)
		return
	}
	rows, err := listVersionRows(req.Context(), r.pool, c.Tenant, agent)
	if err != nil {
		r.fail(w, req, err)
		return
	}
	out := make([]versionResponse, len(rows))
	for i, v := range rows {
		out[i] = toVersionResponse(v, false)
	}
	writeJSON(w, http.StatusOK, map[string]any{"versions": out})
}

func (r *Registry) getVersion(w http.ResponseWriter, req *http.Request) {
	c, err := claims(req)
	if err != nil {
		r.fail(w, req, err)
		return
	}
	v, found, err := loadVersion(req.Context(), r.pool, c.Tenant, req.PathValue("agent"), req.PathValue("hash"))
	if err != nil {
		r.fail(w, req, err)
		return
	}
	if !found {
		notFound("version").write(w)
		return
	}
	writeJSON(w, http.StatusOK, toVersionResponse(v, true))
}
