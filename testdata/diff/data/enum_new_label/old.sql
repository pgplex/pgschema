CREATE TYPE feature_status AS ENUM ('active', 'inactive');

CREATE TABLE feature (
    code text PRIMARY KEY,
    status feature_status NOT NULL
);

INSERT INTO feature (code, status) VALUES
    ('export', 'inactive'),
    ('search', 'active');
