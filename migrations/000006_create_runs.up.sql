-- The state of a run is its latest transition, and every record of a run is
-- written once, so these tables are insert-only like the rest of the schema
-- (ADR-0009).
CREATE TABLE control.runs (
    tenant           text        NOT NULL,
    id               text        NOT NULL,
    agent            text        NOT NULL,
    hash             text        NOT NULL,
    shape            text        NOT NULL,
    kind             text        NOT NULL,
    source           text        NOT NULL,
    parent_run       text,
    delegation_depth integer     NOT NULL,
    started_by       text        NOT NULL,
    input_digest     text        NOT NULL,
    end_user_digest  text        NOT NULL,
    created_at       timestamptz NOT NULL,
    PRIMARY KEY (tenant, id),
    FOREIGN KEY (tenant, agent, hash) REFERENCES control.versions (tenant, agent, hash),
    FOREIGN KEY (tenant, parent_run) REFERENCES control.runs (tenant, id),
    CHECK (shape IN ('task')),
    CHECK (kind IN ('evaluation')),
    CHECK (source IN ('api')),
    CHECK (delegation_depth >= 0),
    CHECK ((parent_run IS NULL) = (delegation_depth = 0))
);

CREATE TABLE control.run_transitions (
    tenant      text        NOT NULL,
    run         text        NOT NULL,
    seq         integer     NOT NULL,
    from_state  text,
    to_state    text        NOT NULL,
    reason      text,
    actor       text        NOT NULL,
    occurred_at timestamptz NOT NULL,
    PRIMARY KEY (tenant, run, seq),
    FOREIGN KEY (tenant, run) REFERENCES control.runs (tenant, id),
    CHECK (seq >= 1),
    CHECK ((seq = 1) = (from_state IS NULL)),
    CHECK ((seq = 1) = (to_state = 'accepted')),
    CHECK (from_state IN ('accepted', 'running')),
    CHECK (to_state IN ('accepted', 'running', 'completed', 'stopped', 'failed')),
    CHECK ((to_state IN ('stopped', 'failed')) = (reason IS NOT NULL)),
    CHECK (to_state <> 'stopped' OR reason IN ('max_steps', 'max_cost')),
    CHECK (to_state <> 'failed' OR reason IN ('model_refusal', 'model_error', 'output_truncated', 'not_started', 'internal'))
);

CREATE TABLE control.run_model_calls (
    tenant                text        NOT NULL,
    run                   text        NOT NULL,
    seq                   integer     NOT NULL,
    request_id            text        NOT NULL,
    stop_reason           text        NOT NULL,
    input_tokens          bigint      NOT NULL,
    output_tokens         bigint      NOT NULL,
    cache_creation_tokens bigint      NOT NULL,
    cache_read_tokens     bigint      NOT NULL,
    cost_micros           bigint      NOT NULL,
    currency              text        NOT NULL,
    occurred_at           timestamptz NOT NULL,
    PRIMARY KEY (tenant, run, seq),
    FOREIGN KEY (tenant, run) REFERENCES control.runs (tenant, id),
    CHECK (seq >= 1),
    CHECK (input_tokens >= 0 AND output_tokens >= 0 AND cache_creation_tokens >= 0 AND cache_read_tokens >= 0),
    CHECK (cost_micros >= 0)
);

-- tool_type, effect, binding_set, and host are the access record of a tool
-- call (ADR-0008). tool is null for a name the model wrote that is not a
-- valid tool name.
CREATE TABLE control.run_steps (
    tenant      text        NOT NULL,
    run         text        NOT NULL,
    step        integer     NOT NULL,
    kind        text        NOT NULL,
    tool        text,
    outcome     text        NOT NULL,
    reason      text,
    tool_type   text,
    effect      text,
    binding_set text,
    host        text,
    started_at  timestamptz NOT NULL,
    ended_at    timestamptz NOT NULL,
    PRIMARY KEY (tenant, run, step),
    FOREIGN KEY (tenant, run) REFERENCES control.runs (tenant, id),
    CHECK (step >= 1),
    CHECK (kind IN ('tool_call', 'answer')),
    CHECK (outcome IN ('executed', 'refused', 'failed')),
    CHECK ((outcome = 'executed') = (reason IS NULL)),
    CHECK (binding_set IN ('test', 'production')),
    CHECK ((kind = 'tool_call') = (binding_set IS NOT NULL)),
    CHECK (kind = 'tool_call' OR (outcome = 'executed' AND tool IS NULL AND tool_type IS NULL AND effect IS NULL AND host IS NULL))
);

-- A resource reference is copied from arguments a model produced. It is kept
-- apart from the step so that it can be deleted with the content of the run.
CREATE TABLE control.run_step_resources (
    tenant        text    NOT NULL,
    run           text    NOT NULL,
    step          integer NOT NULL,
    position      integer NOT NULL,
    resource_type text    NOT NULL,
    resource_ref  text    NOT NULL,
    PRIMARY KEY (tenant, run, step, position),
    FOREIGN KEY (tenant, run, step) REFERENCES control.run_steps (tenant, run, step),
    CHECK (position >= 0)
);

-- The content of a run and the salt of each digest an audit entry holds of
-- it. content is bytea: what a model wrote is stored as it was written, and
-- jsonb would refuse an escaped NUL and reorder an opaque block.
CREATE TABLE control.run_content (
    tenant  text    NOT NULL,
    run     text    NOT NULL,
    kind    text    NOT NULL,
    ordinal integer NOT NULL,
    salt    bytea   NOT NULL,
    content bytea   NOT NULL,
    PRIMARY KEY (tenant, run, kind, ordinal),
    FOREIGN KEY (tenant, run) REFERENCES control.runs (tenant, id),
    CHECK (kind IN ('input', 'end_user', 'model_response', 'tool_arguments', 'tool_result', 'result')),
    CHECK (ordinal >= 0),
    CHECK (octet_length(salt) = 32)
);

GRANT SELECT, INSERT ON control.runs, control.run_transitions,
    control.run_model_calls, control.run_steps, control.run_step_resources,
    control.run_content TO cursus_app;
