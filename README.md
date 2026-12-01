# constellation-pager

The pager service of the Constellation platform. It receives alerts from services, from Grafana, and from platform events, groups duplicate alerts, and keeps the alert history. People acknowledge and resolve alerts.

This release has:

- the intake for services (`POST /v1/alerts`),
- the list, the get, and the activity history of alerts,
- acknowledge and resolve,
- the alert sources with their intake tokens,
- the Grafana intake (`POST /v1/intake/grafana`),
- alerts from the events of a webhook endpoint that the events service disabled,
- the notification channels: email through the email service and webhooks for Slack, Microsoft Teams, Discord, and other receivers,
- the notification queue with retries and the notification log,
- the commands `pager alert-sources import` and `pager rewrap-secrets`.

## Documents

- [Architecture](docs/architecture.md)
- [Configuration](docs/configuration.md)
- [API](docs/api.md)
- [Outputs](docs/outputs.md)
- [Grafana](docs/grafana.md)
- [Events and audit](docs/events-and-audit.md)
- [Operations](docs/operations.md)
- [Retention](docs/retention.md)
- [Development](docs/development.md)

## License

MIT. See `LICENSE`.
