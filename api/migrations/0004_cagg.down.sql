SELECT remove_retention_policy('measurements_1h', if_exists => true);
SELECT remove_continuous_aggregate_policy('measurements_1h', if_exists => true);
DROP VIEW IF EXISTS measurements_1h;
