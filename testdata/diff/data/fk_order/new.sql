CREATE TABLE plan_tier (
    id text PRIMARY KEY,
    name text NOT NULL,
    seat_limit integer
);

CREATE TABLE feature_flag (
    key text NOT NULL,
    tier text NOT NULL REFERENCES plan_tier(id),
    description text,
    PRIMARY KEY (key, tier)
);

INSERT INTO plan_tier (id, name, seat_limit) VALUES
    ('enterprise', 'Enterprise', NULL),
    ('free', 'Free', 3),
    ('team', 'Team', 50);

INSERT INTO feature_flag (key, tier, description) VALUES
    ('audit_log', 'team', 'Audit log retention'),
    ('sso', 'enterprise', 'Single sign-on');
