# Wynncraft Annihilation Probe

Polls Wynncraft every two minutes and serves a calendar of confirmed Prelude to Annihilation events and one tentative forecast. Predictions can be off by hours, and calendar apps may refresh too late to show corrections.

## Run locally

Requires Go 1.22+ and PostgreSQL. The probe applies [migrations](migrations/README.md) on startup. Its database role must be able to create tables and alter, read, and write the events table.

```sh
export DATABASE_URL='postgres://USER:PASSWORD@HOST:5432/DATABASE?sslmode=require'
go run .
```

Open the [subscription page](http://localhost:8080/) and choose one feed to avoid duplicate events.

- [Confirmed events only](http://localhost:8080/annihilation-confirmed.ics)
- [Confirmed events and predictions](http://localhost:8080/annihilation.ics)

For subscriptions, use your deployment’s HTTPS URL. If nginx serves the app under a subpath, redirect the bare path to its trailing-slash URL and strip the prefix when proxying to the app. Anyone with access to the URL can read the event history.

## Test

```sh
go test ./...
go vet ./...
```

For integration tests, set `TEST_DATABASE_URL` to a disposable PostgreSQL database where the test role can create schemas.

## Deploy on Kubernetes

Build and push the Docker image, then set its name and tag in `deployment.yaml`. With `DATABASE_URL` set for the deployment, run

```sh
kubectl create secret generic annihilation-probe --from-literal=DATABASE_URL="$DATABASE_URL"
kubectl apply -f deployment.yaml
kubectl rollout status deployment/annihilation-probe
```
