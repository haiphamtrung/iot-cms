-- 0005: alert rule kind (SPEC §7) — thêm rule offline alongside threshold.
-- Rule offline dùng sentinel metric_key '__offline__'; op/threshold không còn
-- nghĩa vụ NOT NULL tuyệt đối (rule offline không có threshold số) → bỏ
-- NOT NULL ở cột, giữ CHECK op cho row nào có op.

ALTER TABLE alert_rules
    ALTER COLUMN op DROP NOT NULL,
    ALTER COLUMN threshold DROP NOT NULL;

COMMENT ON COLUMN alert_rules.op IS 'NULL chỉ áp dụng cho rule offline (metric_key = __offline__)';
COMMENT ON COLUMN alert_rules.threshold IS 'NULL chỉ áp dụng cho rule offline (metric_key = __offline__)';