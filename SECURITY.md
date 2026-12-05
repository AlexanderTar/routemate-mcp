# Security

## Reporting a vulnerability

Email [security@routemate.city](mailto:security@routemate.city). Do not open a public issue or pull request for a security report.

Do not include a TfL key, a RouteMate API key, a token, or anyone's journey details. A description and the steps to reproduce are enough.

We will acknowledge the report and agree on a fix and a disclosure date with you before anything is made public.

## Supported versions

| Version | Supported |
|---|---|
| 0.1.x | Yes |
| Older | No |

Fixes land on `main` and in the next release. The hosted service at `https://routemate.city` runs a current release.

## Scope

In scope: the `routemate` binary, the hosted server (`routemate serve --hosted`) and its sign-in, OAuth, API key, and billing code, and the Docker image built from this repository.

Out of scope: weaknesses in Transport for London's, Apple's, Google's, Resend's, or Stripe's services themselves, and reports that need physical access to an unlocked machine.

Note that `routemate serve --http` has no sign-in by design. Exposing it to other machines is covered in the [README](README.md#self-host).
