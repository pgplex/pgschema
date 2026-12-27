CREATE TYPE feature_status AS ENUM ('active', 'inactive', 'deprecated');

CREATE TABLE feature (
    code text PRIMARY KEY,
    status feature_status NOT NULL
);

INSERT INTO feature (code, status) VALUES
    ('export', 'deprecated'),
    ('legacy_api', 'deprecated'),
    ('search', 'active');
