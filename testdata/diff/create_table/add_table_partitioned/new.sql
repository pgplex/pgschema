CREATE TABLE public.orders (
    id integer NOT NULL,
    order_date date NOT NULL,
    customer_id integer
) PARTITION BY RANGE (order_date);

CREATE TABLE public."EventLog" (
    "Id" integer NOT NULL,
    "LoggedAt" timestamp NOT NULL,
    "Message" text
) PARTITION BY RANGE ("LoggedAt", "Id");
