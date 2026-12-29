# OIDC authentication (`dependencies/oidc`)

`dependencies/oidc` is an OpenID Connect relying-party toolkit configured from one URI:

- discovery and JWKS, with key rotation handled by refreshing on an unknown `kid`;
- RS256 JWT validation;
- claim-based access rules;
- the OAuth calls a backend-for-frontend needs: authorization URL, code/refresh/client-credentials exchange, and logout URL.

It plugs into grpcmux, where one auth function covers gRPC, REST and Connect, and it also works as plain `net/http` middleware.

## The auth URI

```
oidc://<client_id>:<client_secret>@<issuer host>[/<issuer path>]?scope=...&oidc_logout=false&oidc_audience=<a1 a2>&<claim>=<v1 v2>
```

- **Issuer:** `https://<host><path>`. Discovery (`/.well-known/openid-configuration`) and the JWKS are fetched at startup, and startup fails if either is unreachable, so authentication never fails open. Of each answer of the issuer at most 1 MiB is read; a discovery document or a JWKS with more is an error.
- **Client secret:** may be empty for a public client using PKCE. Keep the `:`.
- **`scope`:** defaults to `openid profile email`.
- **`oidc_logout=false`:** selects the Cognito-style `logout_uri` logout instead of OIDC RP-initiated logout.
- **`oidc_audience`:** the audiences a token may be issued for, separated by spaces or commas. A token needs one of them in `aud`. Without the parameter that is the client id; with it, the client id counts only when it is in the list. See [Several audiences](#several-audiences).
- **Any other parameter is an access rule** on a JWT claim:

| Rule | Admits tokens whose |
|---|---|
| `groups=labs%20admin` | `groups` claim contains `labs` or `admin` |
| `data.email=i%40example.com` | `data.email` (exact key `data.email` first, then nested `{"data":{"email":...}}`) is `i@example.com` |
| `groups=admin&sub=uid1%20uid2&email=a%40x.com%20b%40y.com` | groups contains `admin` **and** sub is `uid1` or `uid2` **and** email is `a@x.com` or `b@y.com` |

Within one parameter, values separated by spaces or commas are alternatives (OR); different parameters must all match (AND). String and array claims are treated the same, and numbers and booleans compare by their JSON text. No claim name is special: the parameter name is the claim path exactly as written (`groups` does not read a `group` claim, or the other way round). A rule with no values (`groups=`) fails at startup. A URI with no rules admits every valid token.

### Several audiences

Without `oidc_audience` a token is accepted when it was issued for the client of the URI. That is too narrow for a service that several applications call, each with a client of its own, and for one that has an audience of its own at the issuer:

| `oidc_audience` | Accepts tokens for |
|---|---|
| not set | the client id |
| `web%20mobile` | the clients `web` and `mobile` |
| `https://api.example.com` | the API only. The ID tokens of the client, whose audience is the client id, are not accepted as access tokens |
| `web%20https://api.example.com` | both |

In the access log and for a rate limit by caller, `client_id` is then the audience the token was accepted for: the first of the list that it names.

## As a dependency with grpcmux

```go
type Dependencies struct {
	dependencies.Dependency
	Auth *oidc.Provider `required:"false"` // dependencies.auth: oidc://client:secret@account.example.com?groups=admin
}

gs := grpcmux.NewServer(
	grpcmux.WithConfig(&cfg.Apis),
	grpcmux.WithAuthFunc(cfg.Dependencies.Auth.AuthFunc()),
	grpcmux.WithNoAuthPrefixes("/auth.v1.AuthService/Authorize"), // public endpoints
)
```

`AuthFunc` reads the `authorization` metadata, which grpcmux fills from the HTTP header for REST and Connect requests. It then validates the token and applies the access rules:

- A missing or invalid token returns **UNAUTHENTICATED** (401).
- A valid token that fails a rule returns **PERMISSION_DENIED** (403), and the user's `sub` is added to the request log.
- A token that cannot be checked returns **UNAVAILABLE** (503): its key is not known yet, and the issuer does not answer. What went wrong is in the request log as `issuer_error`.
- On success the claims are in the context (`oidc.FromContext(ctx)`), and `user_id`, `client_id` and `project_id` appear on the access log line through `mux.AuthInfo`.

On a nil `*Provider`, which happens when the optional dependency is left unconfigured, `AuthFunc` admits every request. That gives you an "authentication off" mode without a separate code path.

To add your own steps, wrap it, for example to inject a trace ID before the check:

```go
authenticate := provider.AuthFunc()
gs := grpcmux.NewServer(grpcmux.WithAuthFunc(func(ctx context.Context) (context.Context, error) {
	injectTraceContext(ctx)
	return authenticate(ctx)
}))
```

In a handler:

```go
claims, ok := oidc.FromContext(ctx)
role, _ := claims.Lookup[string]("user.role")   // any claim, dotted paths reach nested objects
groups := claims.Strings("groups")                // any claim flattened to strings, like the access rules
```

## Conditions in code

The access rules of the URI say what a claim has to contain; a token that fails one is valid, but not allowed in (403). What they cannot say, such as a claim that must not be there, is a condition in code. A token that fails it is not valid for this service (401):

```go
auth := cfg.Dependencies.Auth
auth.Require(oidc.Unbound)
auth.Require(func(c *oidc.Claims) error {
	if c.Sub == "" {
		return errors.New("no subject")
	}
	return nil
})
```

The caller reads the error: `invalid token: no subject`. A condition holds for `ValidateToken`, `Authenticate`, `Middleware` and `AuthFunc`, so also for an ID token that a service validates. Add conditions at the start, before the provider is used. On a nil `*Provider`, `Require` does nothing.

`oidc.Unbound` refuses a token that is bound to a key: one with a `cnf` claim (RFC 7800), as issuers make for clients that use DPoP (RFC 9449) or mutual TLS (RFC 8705). Such a token is good only together with a proof that the caller has the key, so that nobody else can use it. `dependencies/oidc` does not check the proof, and without the condition it accepts the token from whoever holds it, like any other: what the binding was meant for is lost. Require `oidc.Unbound`, unless the service checks the proof itself or takes bound tokens as plain ones on purpose, for example while its clients move to DPoP.

## When the issuer does not answer

A provider keeps the keys of its issuer, so tokens whose key it knows are checked without the issuer, and go on being accepted or refused while it is away. A token with another key, as after the issuer has changed its keys, needs the issuer. When that does not answer, nobody can say whether the token is good, and the error is `oidc.ErrIssuerUnavailable`: 503, `UNAVAILABLE`. It is not `oidc.ErrInvalidToken`, because a client that hears 401 renews its token or signs its user in again, which does not help here and asks more of an issuer that is in trouble. A client that hears 503 comes again with the same token.

An answer with a key set in which there is no RSA key for signatures counts as none: the keys that are known stay, and a token with another key gets 503. A service that starts then does start, because a new issuer has no key before its first token. That token has it ask again.

```go
claims, err := p.ValidateToken(ctx, token)
switch {
case errors.Is(err, oidc.ErrIssuerUnavailable): // 503: try again later
case err != nil:                                // 401
}
```

The text of the error names what was asked for and where, so give it to a log and not to the caller. `AuthFunc` and `Middleware` do that.

## When the issuer is not reachable at startup

By default `Init`/`New` fetch discovery and the JWKS and fail when the issuer is down. That is the right default for a relying party, because it fails closed. Some services can't start that way, for example a service whose issuer is the service itself: its port isn't listening yet while dependencies initialize. Build those providers with `oidc.WithLazyDiscovery(ttl)`:

```go
cfg, err := oidc.ParseURL(u)
p, err := oidc.New(ctx, cfg, oidc.WithLazyDiscovery(time.Hour)) // no network call here

d, err := p.Discover(ctx)                // first call fetches; refetched after the TTL
url := p.AuthorizationURL(oidc.AuthRequest{...})
```

`ValidateToken`, `Authenticate`, `AuthFunc` and `Exchange` load discovery and keys themselves. `AuthorizationURL` and `LogoutURL` take no context and use the current document, so call `Discover` first. A failed refetch keeps serving the previous document; only the very first load can fail.

## Without grpcmux

```go
p, err := oidc.Open(ctx, os.Getenv("AUTH_URI"))
mux.Handle("/api/", p.Middleware(api))   // net/http; 401/403 with WWW-Authenticate and a JSON body, 503 with the body alone

claims, err := p.Authenticate(ctx, r.Header.Get("Authorization"))
status := oidc.HTTPStatus(err)            // 200, 401, 403, 503 or 500
```

## Backend-for-frontend calls

```go
url := p.AuthorizationURL(oidc.AuthRequest{RedirectURI: cb, State: state, CodeChallenge: challenge})
tok, err := p.Exchange(ctx, oidc.AuthorizationCode{Code: code, RedirectURI: cb, CodeVerifier: verifier})
tok, err  = p.Exchange(ctx, oidc.RefreshToken(refresh))
tok, err  = p.Exchange(ctx, oidc.ClientCredentials{})
logout, err := p.LogoutURL(postLogoutRedirect, tok.IDToken)
```

A non-200 response from the token endpoint is returned as a `*oidc.TokenError`, which carries the issuer's RFC 6749 `error` and `error_description`. Get it with `errors.AsType[*oidc.TokenError](err)`.

## Contract

The validation rules and access-rule semantics are a cross-language contract. The validation rules are: RS256 only, `kid` required, issuer and `aud` = client id, `exp`/`nbf`/`iat` checked with 60s clock skew, and `typ`/`token_use` markers. `oidc_audience` is not in the shared cases: an implementation that does not know it takes it for an access rule and refuses every token. `dependencies/oidc/testdata/*.json` holds the same cases that other implementations are tested against, for example the scaffold project's Python and Rust backends. Error texts are part of that contract, so change them only together with the cases.
