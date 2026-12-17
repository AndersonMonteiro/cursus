-- A binding is the latest revision of its key, and a removal is a revision
-- too, so this table is insert-only like the rest of the schema (ADR-0008).
CREATE TABLE control.bindings (
    tenant      text        NOT NULL,
    agent       text        NOT NULL,
    binding_set text        NOT NULL,
    tool        text        NOT NULL,
    revision    integer     NOT NULL,
    removed     boolean     NOT NULL,
    url         text,
    secret_ref  text,
    created_at  timestamptz NOT NULL,
    created_by  text        NOT NULL,
    PRIMARY KEY (tenant, agent, binding_set, tool, revision),
    FOREIGN KEY (tenant, agent) REFERENCES control.agents (tenant, name),
    CHECK (binding_set IN ('test', 'production')),
    CHECK (revision >= 1),
    CHECK (removed = (url IS NULL)),
    CHECK (removed = (secret_ref IS NULL))
);

GRANT SELECT, INSERT ON control.bindings TO cursus_app;
