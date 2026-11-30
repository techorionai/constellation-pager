# constellation-pager

The pager service of the Constellation platform. It receives alerts from services (and, in a later release, from Grafana and from platform events), groups duplicate alerts, and keeps the alert history. People acknowledge and resolve alerts.

This release has the service base and the alert operations:

- the intake for services (`POST /v1/alerts`),
- the list, the get, and the activity history of alerts,
- acknowledge and resolve.

The alert source operations and the Grafana intake return `501 not_implemented` until techorionai/constellation-pager#2.

## Documents

- [Architecture](docs/architecture.md)
- [Configuration](docs/configuration.md)
- [API](docs/api.md)
- [Events and audit](docs/events-and-audit.md)
- [Retention](docs/retention.md)
- [Development](docs/development.md)

## License

MIT. See `LICENSE`.
