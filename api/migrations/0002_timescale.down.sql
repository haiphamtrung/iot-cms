-- measurements_1h down nằm ở 0004_cagg.down.sql (chạy trước file này khi down)
SELECT remove_retention_policy('measurements', if_exists => true);
SELECT remove_compression_policy('measurements', if_exists => true);
ALTER TABLE measurements DISABLE compression;
DROP TABLE IF EXISTS measurements;
-- extension giữ lại (có thể dùng chung)