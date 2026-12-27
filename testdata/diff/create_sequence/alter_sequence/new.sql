CREATE SEQUENCE public.user_id_seq INCREMENT BY 5 CYCLE;
CREATE SEQUENCE public.order_id_seq AS integer START WITH 1000;
-- The type change must not leave a bound of the old type, or lose one that is set
CREATE SEQUENCE public.batch_id_seq AS integer;
CREATE SEQUENCE public.countdown_seq AS integer INCREMENT BY -1 MINVALUE -32768;
