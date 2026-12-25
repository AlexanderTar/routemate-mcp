# Changelog

All notable changes to this project are documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Added

- A short facts block and more questions and answers on the home page.

### Changed

- The home page title and first paragraph say that RouteMate is an MCP server and connector for London journey planning.

### Fixed

- Search engines can read the sign-in and account pages' request not to be listed, instead of being blocked from them.

## [1.1.0] - 2026-12-05

### Added

- Ready-made prompts that assistants can offer as shortcuts, with suggestions for station and line names as you type.
- Tool annotations (all tools are read-only) and server icons.
- Example prompts in the README and on the home page.

### Fixed

- Venue names with a business or city around them, such as a shop inside a centre, now resolve to the venue. When nothing matches, the error names the closest match and suggests a postcode or address.
- Tool descriptions say plainly that a location can be a postcode, a place or station name, a street address, a venue or business, or coordinates.

### Added

- Ready-made MCP prompts for clients that show them: `plan_trip`, `next_departures`, `line_status`, `station_access`, and `recheck_route`.
- Example prompts in the README and on the hosted home page.
- Suggestions for station and line names while you fill in a prompt (MCP completions).
- Server and tool icons, a website link, and fuller tool annotations (not destructive, safe to repeat).

### Changed

- The server instructions and tool descriptions say what a location can be: a postcode, place or station name, street address, venue or business name, or coordinates.
- A place that cannot be resolved is answered with the closest match found and what to give instead. `find_places` lists the matches when a name fits several.

### Fixed

- A venue with a business name or the city around it, such as a calendar location, now resolves to the venue.

## [1.0.1] - 2026-12-05

### Fixed

- Icons are served at the standard root addresses: `/favicon.ico` (16, 32, and 48 px), `/favicon.svg`, and `/apple-touch-icon.png`.
- Opening the connector address (`/mcp`) in a browser now goes to the home page. Assistants connecting to it are unaffected.

### Added

- The hosted server serves `/favicon.ico` (16, 32 and 48 px), `/favicon.svg` and `/apple-touch-icon.png` at the root.

### Changed

- Opening the hosted `/mcp` address in a browser redirects to the home page. MCP clients get the same answers as before.

## [1.0.0] - 2026-12-05

First release.

### Added

- Six read-only tools: `plan_journey`, `check_route`, `find_places`, `get_departures`, `get_line_status`, and `get_station_access`.
- Journey options for now or a later date, with the known issues on every leg: delays and closures, planned works, bus diversions, lift faults and step-free access, road works, and crowding.
- Local use on your own TfL key: `routemate serve --stdio`, and `routemate serve --http` for streamable HTTP on loopback.
- Hosted server (`routemate serve --hosted`) with OAuth, sign-in with Apple, Google, or an email link, API keys, paid plans through Stripe, account deletion, daily database snapshots, and operator commands (`routemate admin`). The public instance is at `https://routemate.city/mcp`.
- A `Dockerfile` for self-hosting, and a guide for Railway.

### Security

- The TfL key is sent only as a request header, and keys, tokens, places, and coordinates are removed from logs.

[Unreleased]: https://github.com/AlexanderTar/routemate-mcp/compare/v1.1.0...HEAD
[1.1.0]: https://github.com/AlexanderTar/routemate-mcp/compare/v1.0.1...v1.1.0
[1.0.1]: https://github.com/AlexanderTar/routemate-mcp/compare/v1.0.0...v1.0.1
[1.0.0]: https://github.com/AlexanderTar/routemate-mcp/releases/tag/v1.0.0
