CREATE OR REPLACE TRIGGER employees_audit_args_trigger
    AFTER INSERT ON employees
    FOR EACH ROW
    EXECUTE FUNCTION update_last_modified('a,b', 'x,  y', '{p,q}', 'it''s', 'c;d');

CREATE OR REPLACE TRIGGER employees_insert_timestamp_trigger
    AFTER INSERT ON employees
    FOR EACH ROW
    EXECUTE FUNCTION update_last_modified();

CREATE OR REPLACE TRIGGER employees_last_modified_trigger
    BEFORE UPDATE ON employees
    FOR EACH ROW
    EXECUTE FUNCTION update_last_modified();

COMMENT ON TRIGGER employees_last_modified_trigger ON employees IS 'Updates last_modified timestamp on every row update';

CREATE OR REPLACE TRIGGER employees_salary_update_trigger
    BEFORE UPDATE OF salary ON employees
    FOR EACH ROW
    EXECUTE FUNCTION update_last_modified();

CREATE OR REPLACE TRIGGER employees_truncate_log_trigger
    AFTER TRUNCATE ON employees
    FOR EACH STATEMENT
    EXECUTE FUNCTION update_last_modified();

CREATE OR REPLACE TRIGGER trg_employee_emails_insert
    INSTEAD OF INSERT ON employee_emails
    FOR EACH ROW
    EXECUTE FUNCTION insert_employee_emails();
