-- 0005 down: xoá rule offline (sentinel) trước, rồi siết lại NOT NULL.
DELETE FROM alert_rules WHERE metric_key = '__offline__';

ALTER TABLE alert_rules
    ALTER COLUMN op SET NOT NULL,
    ALTER COLUMN threshold SET NOT NULL;

DROP COMMENT ON COLUMN alert_rules.op;
DROP COMMENT ON COLUMN alert_rules.threshold;