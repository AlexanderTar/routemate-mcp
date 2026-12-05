# Sign in with Apple and Google

The hosted server runs both as server-side redirect flows, then continues into
the same Firebase sign-in as `POST /signin/token`.

| Path | What it does |
|---|---|
| `GET /signin/google?next=` | Sends the browser to Google (authorization code, PKCE, nonce) |
| `GET /signin/google/callback` | Finishes the Google sign-in |
| `GET /signin/apple?next=` | Sends the browser to Apple (`form_post`, scope `name email`, nonce) |
| `POST /signin/apple/callback` | Finishes the Apple sign-in |

`next` must be a path on this site; anything else becomes `/apps`.

Each start makes a state, a nonce and a `__Host-` cookie that only that browser
holds. A callback signs in once, within 10 minutes, and only in the browser that
started. The provider gets the SHA-256 of the nonce; Firebase gets the nonce
itself and checks the two match.

Pending sign-ins live in memory, so a restart makes anyone half way through start
again, and a second replica would need them in the database.

Apple's callback is a cross-site POST. Its cookie is `SameSite=None; Secure`, and
any cross-origin protection put in front of the server must let
`POST /signin/apple/callback` through.

## Settings

| Variable | Value |
|---|---|
| `ROUTEMATE_FIREBASE_API_KEY` | Web API key of your Firebase project (a public identifier) |
| `ROUTEMATE_GOOGLE_CLIENT_ID` | Your Google OAuth web client ID |
| `ROUTEMATE_GOOGLE_CLIENT_SECRET` | That client's secret. Secret |
| `ROUTEMATE_APPLE_SERVICES_ID` | Your Apple Services ID |
| `ROUTEMATE_APPLE_TEAM_ID` | Your Apple developer team ID |
| `ROUTEMATE_APPLE_KEY_ID` | The ID of your Sign in with Apple key |
| `ROUTEMATE_APPLE_KEY_PATH` | Path to the `.p8` key file for that key ID. Secret; never commit it |
| `ROUTEMATE_APPLE_KEY` | The `.p8` body itself (preferred on hosts without secret files, such as Railway: set it with `railway variable set ROUTEMATE_APPLE_KEY --stdin < AuthKey_<key-id>.p8`). Wins over the key path. Secret; never commit it |

`serve --hosted` reads them at startup. A provider with a setting missing, or an
unreadable or wrong key, is off: its two paths answer 404 and startup logs
`google sign-in is off` or `apple sign-in is off` with the setting to fix. The
Firebase API key is needed by both.

The callback URLs are built from `ROUTEMATE_BASE_URL`, and the Firebase ID
token is checked against `ROUTEMATE_FIREBASE_PROJECT`.

## Console steps

Below, `<host>` is the host of each deployment that signs people in.

1. Google Cloud console, your project, Google Auth Platform, Clients: open the
   web client whose ID you set above and add
   `https://<host>/signin/google/callback` to its authorised redirect URIs. It
   also needs `https://<firebase-project>.firebaseapp.com/__/auth/handler`.
2. Copy that client's secret (or add one) into `ROUTEMATE_GOOGLE_CLIENT_SECRET`.
3. Apple developer, Identifiers, Services IDs, your Services ID: add `<host>`
   and the return URL `https://<host>/signin/apple/callback`.
4. Firebase console, your project: copy the Web API key from Project settings
   into `ROUTEMATE_FIREBASE_API_KEY`. Under Authentication, Sign-in method,
   enable Google and Apple.

## Logs

A failed sign-in logs the provider, the step, the HTTP status and the provider's
error name. Codes, tokens, secrets, keys and the provider's error descriptions
are never logged.
