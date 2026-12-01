ALTER TABLE alert_activities DROP COLUMN channel_id;
ALTER TABLE alert_activities DROP COLUMN notification_id;
DROP TABLE notifications;
DROP TABLE notification_channels;
