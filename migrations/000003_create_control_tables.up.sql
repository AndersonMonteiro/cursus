CREATE TABLE control.agents (
    tenant     text        NOT NULL,
    name       text        NOT NULL,
    created_at timestamptz NOT NULL,
    created_by text        NOT NULL,
    PRIMARY KEY (tenant, name)
);

CREATE TABLE control.versions (
    tenant        text        NOT NULL,
    agent         text        NOT NULL,
    hash          text        NOT NULL,
    spec          jsonb       NOT NULL,
    created_at    timestamptz NOT NULL,
    created_by    text        NOT NULL,
    supersedes    text,
    change_reason text,
    PRIMARY KEY (tenant, agent, hash),
    FOREIGN KEY (tenant, agent) REFERENCES control.agents (tenant, name),
    FOREIGN KEY (tenant, agent, supersedes) REFERENCES control.versions (tenant, agent, hash),
    CHECK (change_reason IN ('spec_change', 'model_retired', 'tool_contract_changed')),
    CHECK ((supersedes IS NULL) = (change_reason IS NULL))
);

CREATE TABLE control.version_documents (
    tenant          text        NOT NULL,
    agent           text        NOT NULL,
    hash            text        NOT NULL,
    kind            text        NOT NULL,
    revision        integer     NOT NULL,
    digest          text        NOT NULL,
    previous_digest text,
    content         jsonb       NOT NULL,
    created_at      timestamptz NOT NULL,
    created_by      text        NOT NULL,
    PRIMARY KEY (tenant, agent, hash, kind, revision),
    FOREIGN KEY (tenant, agent, hash) REFERENCES control.versions (tenant, agent, hash),
    CHECK (kind IN ('threat_model', 'design_record')),
    CHECK (revision >= 1),
    CHECK ((revision = 1) = (previous_digest IS NULL))
);

CREATE TABLE control.version_transitions (
    tenant      text        NOT NULL,
    agent       text        NOT NULL,
    hash        text        NOT NULL,
    seq         integer     NOT NULL,
    from_state  text,
    to_state    text        NOT NULL,
    actor       text        NOT NULL,
    reason      text,
    occurred_at timestamptz NOT NULL,
    PRIMARY KEY (tenant, agent, hash, seq),
    FOREIGN KEY (tenant, agent, hash) REFERENCES control.versions (tenant, agent, hash),
    CHECK (seq >= 1),
    CHECK ((seq = 1) = (from_state IS NULL)),
    CHECK (from_state IN ('draft', 'active', 'suspended', 'deprecated', 'retired')),
    CHECK (to_state IN ('draft', 'active', 'suspended', 'deprecated', 'retired')),
    CHECK (to_state <> 'suspended' OR reason IS NOT NULL)
);

-- The current state of a version is its latest transition, so the
-- application role never updates a row of this schema (ADR-0006).
GRANT USAGE ON SCHEMA control TO cursus_app;
GRANT SELECT, INSERT ON control.agents, control.versions,
    control.version_documents, control.version_transitions TO cursus_app;
