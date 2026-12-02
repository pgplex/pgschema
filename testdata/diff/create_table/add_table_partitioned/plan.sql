CREATE TABLE IF NOT EXISTS "EventLog" (
    "Id" integer NOT NULL,
    "LoggedAt" timestamp NOT NULL,
    "Message" text
) PARTITION BY RANGE ("LoggedAt", "Id");

CREATE TABLE IF NOT EXISTS orders (
    id integer NOT NULL,
    order_date date NOT NULL,
    customer_id integer
) PARTITION BY RANGE (order_date);
