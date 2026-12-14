SELECT remove_retention_policy('measurements', if_exists => true);
DROP TABLE IF EXISTS measurements;
