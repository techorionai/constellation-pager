# constellation-pager

The pager service of the Constellation platform. It receives alerts from services, from Grafana, and from platform events, groups duplicate alerts, and keeps the alert history. People acknowledge and resolve alerts.

This release has:

- the intake for services (`POST /v1/alerts`),
- the list, the get, and the activity history of alerts,
- acknowledge and resolve,
- the alert sources with their intake tokens,
- the Grafana intake (`POST /v1/intake/grafana`),
- alerts from the events of a webhook endpoint that the events service disabled,
- the command `pager alert-sources import`.

## Documents

- [Architecture](docs/architecture.md)
- [Configuration](docs/configuration.md)
- [API](docs/api.md)
- [Grafana](docs/grafana.md)
- [Events and audit](docs/events-and-audit.md)
- [Operations](docs/operations.md)
- [Retention](docs/retention.md)
- [Development](docs/development.md)

## License

MIT. See `LICENSE`.
