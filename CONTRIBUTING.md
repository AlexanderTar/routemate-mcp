# Contributing

Thanks for helping. Please read the [Code of Conduct](CODE_OF_CONDUCT.md) first. To report a security problem, use [SECURITY.md](SECURITY.md), not an issue.

## Build from source

You need Go 1.27.1 or later (`go.mod` sets it) and, for the container checks only, Docker.

```sh
git clone https://github.com/AlexanderTar/routemate-mcp
cd routemate-mcp
go build ./...
go test ./...
```

The tests run on recorded data and need no key and no network.

## Checks to run before you open a pull request

CI runs these. Run each once on a clean tree:

```sh
go vet ./...
go tool staticcheck ./...
go tool golangci-lint run ./...
go test -race -count=1 ./...
go build ./...
docker build -t ljmcp:verify .
scripts/container-smoke.sh ljmcp:verify
```

`staticcheck` and `golangci-lint` are tool dependencies in `go.mod`, so `go tool` runs the pinned versions. The last two commands need Docker.

## Tests first

Write the test that fails before you write the fix or the feature, and check that it fails for the reason you expect. Tests must exercise behaviour: a test that only matches source text or asserts that a mock was called is not evidence. Never weaken, skip, or loosen a test to get a green run.

Tests never reach TfL, Apple, Google, Resend, or Stripe. They use recorded responses in the `testdata` folders and fakes in the test files. Add a recording, with keys and personal data removed, when you need a new response.

## The TfL key

Live tests are optional and need your own key from the [TfL API portal](https://api-portal.tfl.gov.uk/):

```sh
TFL_APP_KEY=your-key go test -tags live -count=1 ./...
```

The key is only ever sent to TfL in the `app_key` HTTP header. Never put it in a URL (TfL echoes query strings back in responses), a log line, an error, a fixture, or a commit.

## Code

- `gofmt` and `goimports` formatting, checked by `golangci-lint`.
- [docs/code-conventions.md](docs/code-conventions.md) has the rules that are not obvious from the code, such as how the TfL cache merges concurrent requests.
- Every tool is read-only. Open an issue first if you think one should change something.

## Prose

Write the product as "RouteMate". Use lowercase `routemate` only for identifiers (the binary, domains, and paths), in backticks. Use British spelling, Oxford commas, and no long dashes.

## Commits and pull requests

Use short conventional messages (`fix: ...`, `feat: ...`, `docs: ...`, `chore: ...`) and keep each commit to one logical change.

This project uses the [Developer Certificate of Origin](https://developercertificate.org/) version 1.1. There is no contributor licence agreement. Sign off every commit:

```sh
git commit -s
```

That adds a `Signed-off-by` line. By adding it, you certify the DCO: you wrote the change, or you can submit it under the project's Apache-2.0 licence. Please also sign your commits cryptographically (`git commit -S`).

Open the pull request against `main`, fill in the template, and make sure every check above passes. Keep it small and focused. Open an issue first for a large change.
