-- One row for each credential issued to an agent, insert-only like the rest
-- of the schema. The row holds no token and no key (ADR-0011).
CREATE TABLE control.credentials (
    tenant      text        NOT NULL,
    id          text        NOT NULL,
    kind        text        NOT NULL,
    agent       text        NOT NULL,
    version     text        NOT NULL,
    run         text        NOT NULL,
    step        integer     NOT NULL,
    tool        text        NOT NULL,
    binding_set text        NOT NULL,
    issued_at   timestamptz NOT NULL,
    expires_at  timestamptz NOT NULL,
    PRIMARY KEY (tenant, id),
    FOREIGN KEY (tenant, agent, version) REFERENCES control.versions (tenant, agent, hash),
    CHECK (kind IN ('run_token')),
    CHECK (binding_set IN ('test', 'production')),
    CHECK (step >= 0),
    CHECK (expires_at > issued_at)
);

GRANT SELECT, INSERT ON control.credentials TO cursus_app;
