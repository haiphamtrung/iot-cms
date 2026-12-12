SELECT remove_retention_policy('measurements_1h', if_exists => true);
SELECT remove_continuous_aggregate_policy('measurements_1h', if_exists => true);
DROP VIEW IF EXISTS measurements_1h;
SELECT remove_retention_policy('measurements', if_exists => true);
SELECT remove_compression_policy('measurements', if_exists => true);
ALTER TABLE measurements DISABLE compression;
DROP TABLE IF EXISTS measurements;
-- extension giữ lại (có thể dùng chung)