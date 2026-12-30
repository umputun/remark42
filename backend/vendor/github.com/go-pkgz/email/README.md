# email sending library

[![Build Status](https://github.com/go-pkgz/email/workflows/build/badge.svg)](https://github.com/go-pkgz/email/actions) [![Coverage Status](https://coveralls.io/repos/github/go-pkgz/email/badge.svg?branch=master)](https://coveralls.io/github/go-pkgz/email?branch=master) [![Go Reference](https://pkg.go.dev/badge/github.com/go-pkgz/email.svg)](https://pkg.go.dev/github.com/go-pkgz/email)

The library is a wrapper around the stdlib `net/smtp` simplifying email sending. It supports authentication, SSL/TLS,
user-specified SMTP servers, content-type, charset, multiple recipients and more.

Usage example:

```go
client := email.NewSender("localhost", email.ContentType("text/html"), email.Auth("user", "pass"))
err := client.Send("<html>some content, foo bar</html>",
	email.Params{From: "me@example.com", To: []string{"to@example.com"}, Subject: "Hello world!",
		Attachments: []string{"/path/to/file1.txt", "/path/to/file2.txt"},
		InlineImages: []string{"/path/to/image1.png", "/path/to/image2.png"},
	})
```

## options

`NewSender` accepts a number of options to configure the client:

- `Port`: SMTP port (default: 25)
- `TLS`: Use TLS SMTP (default: false)
- `STARTTLS`: Use STARTTLS (default: false)
- `InsecureSkipVerify`: skip certificate verification (default: false)
- `HELOHost`: SMTP HELO/EHLO hostname (default: empty, greets as `localhost`). Some servers reject `localhost`,
  e.g. Postfix with `reject_non_fqdn_helo_hostname`. Not applied to a custom client set with `SMTP`.
- `Auth(user, password)`: Username and password for SMTP authentication (default: empty, no authentication).
  Authentication needs an encrypted connection (`TLS` or `STARTTLS`) unless the server is `localhost`, `127.0.0.1`
  or `::1`; it is skipped when the user name or the password is empty.
- `LoginAuth`: Use [LOGIN mechanism](https://www.ietf.org/archive/id/draft-murchison-sasl-login-00.txt) instead of PLAIN mechanism for SMTP authentication, e.g. this is relevant for Office 365 and Outlook.com
- `ContentType`: Content type for the email (default: "text/plain", also used when set empty)
- `Charset`: Charset for the email (default: "utf-8")
- `TimeOut`: Timeout for the TCP connect and, with `TLS`, the TLS handshake (default: 30 seconds); use `SendContext`
  with a deadline to bound the whole send
- `Log`: Logger to use (default: no logging). The text of a message is not logged, only its length
- `SMTP`: Set custom smtp client (default: none). The client is used for one `Send`, `SendContext` or `SendBatch`
  call, which closes it at the end, with `QUIT` or with `Close`. Of the options above only `Auth` and `LoginAuth`
  apply to its connection.

See [go docs](https://pkg.go.dev/github.com/go-pkgz/email#Option) for `Option` functions.

_Options should be passed to `NewSender` after the mandatory first (host) parameter._

## sending email

To send email user need to create a sender first and then use `Send` method. The method accepts two parameters:

- email content (string)
- parameters (`email.Params`)
  ```go
  type Params struct {
      From            string   // From email field
      To              []string // Recipients, each "addr" or "Name <addr>"
      Subject         string   // Email subject
      UnsubscribeLink string   // POST, https://support.google.com/mail/answer/81126 -> "Use one-click unsubscribe"
      InReplyTo       string   // Message-ID of the message this one replies to, without angle brackets; written as In-Reply-To
      Attachments     []string // Attachments path
      InlineImages    []string // Embedding directly to email body, referred to by Content-Id (cid), see below
  }
  ```

See [go docs](https://pkg.go.dev/github.com/go-pkgz/email#Sender.Send) for `Send` function.

HTML refers to an inline image by its Content-Id with `cid:`. An image keeps its file name as the Content-Id,
`<logo.png>` referred to as `cid:logo.png`, when no other image in `InlineImages` has the same file name and the name
is a valid Content-Id: parts of ASCII letters, digits and `` !#$%&'*+-/=?^_`{|}~ `` joined by single dots, with no
dot at either end, and optionally one `@` between two such parts, as in `logo@2x.png`. A `cid:` URL percent-encodes
the characters `` # % / ? ^ ` { | } `` of such a name, so `<50%.png>` is referred to as `cid:50%25.png`. Any other
image, including each image whose file name appears more than once in the list, gets the generated Content-Id
`<N.name>`, where `N` is the position of the image in `InlineImages`, counting from 0, and `name` is the file name
with every character other than ASCII letters, digits, dots, hyphens and underscores replaced by an underscore and
with an underscore in place of an empty part (`.hidden.png` becomes `_.hidden.png`). When a kept file name is already
`N.name`, the generated one is `N-1.name`, or `N-2.name` if that is taken too, and so on. So the images of
`InlineImages: []string{"/path/to/logo.png", "/path/to/my photo.jpg"}` are shown with `<img src="cid:logo.png">` and
`<img src="cid:1.my_photo.jpg">`.

`Send` returns an error without sending anything when `To` is empty ("no recipients") or holds an empty or blank
address ("empty recipient"), when `From` is empty or blank ("no sender"), when `From` or an address in `To` is not
a valid address and has a `>` before its end, as `a>b@example.com` does, and when `From`, `To`, `Subject`,
`UnsubscribeLink`, `InReplyTo` or the file name of an attachment or an inline image contains CR or LF, which would
break the value out of its header. Commas, semicolons and spaces after the last `>` don't count, so
`John <john@example.com>,` is sent as given. A local part with special characters needs quotes, as in
`"john doe"@example.com`. An SMTP reply rejecting a command stays reachable in the returned error as
`*textproto.Error` with the reply code:

```go
var reply *textproto.Error
if errors.As(err, &reply) {
	log.Printf("smtp server replied %d: %v", reply.Code, err)
}
```

`SendContext` takes the same parameters with a context added and is the way to bound the time spent on sending.
The `TimeOut` option covers the connection setup only, while the context covers the whole SMTP transaction,
so a server accepting the connection and stalling afterwards terminates the send instead of blocking the caller:

```go
ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
defer cancel()
err := client.SendContext(ctx, "some content", email.Params{From: "me@example.com", To: []string{"to@example.com"}})
```

A custom smtp client set with the `SMTP` option owns its connection, and such a transaction can't be
terminated in the middle; the context is checked before it starts in that case.

`SendBatch` sends several messages over a single connection, authenticating once. A message the server rejects
doesn't stop the batch, unless a custom smtp client set with the `SMTP` option has no `Reset() error` method
to abort the failed transaction; then the batch stops at that message. The returned `*email.BatchError` tells
which messages failed, and any other error means the session couldn't be set up and nothing was sent:

```go
err := client.SendBatch(ctx, []email.Message{
	{Text: "first", Params: email.Params{From: "me@example.com", To: []string{"one@example.com"}}},
	{Text: "second", Params: email.Params{From: "me@example.com", To: []string{"two@example.com"}}},
})
var batchErr *email.BatchError
if err != nil && !errors.As(err, &batchErr) {
	return err
}
if batchErr != nil {
	for i, e := range batchErr.Errs {
		if e != nil {
			log.Printf("message %d failed: %v", i, e)
		}
	}
}
```

## technical details

- Content-Transfer-Encoding set to `quoted-printable`
- Custom SMTP client (`smtp.Client` from stdlib) can be set by user with `SMTP` option. In this case it will be used instead of making a new smtp client internally, for one send: the send closes it at the end, and connection options other than `Auth` and `LoginAuth` do not apply to it.
- Logger can be set with `Log` option. It should implement `email.Logger` interface with a single `Logf(format string, args ...interface{})` method. By default, "no logging" internal logger is used. This interface is compatible with the `go-pkgz/lgr` logger.
- The library has no external dependencies, except for testing. It uses the stdlib `net/smtp` package.
- SSL/TLS supported with `TLS` option (usually on port 465) as well as with `STARTTLS` (usually on port 587).

## limitations

This library is not intended to be used for sending a lot of massive emails with
low latency requirements. The intended use case is sending simple messages, like alerts, notification and so on.
For example, sending alerts from a monitoring system, or for authentication-related emails, i.e. "password reset email",
"verification email", etc.
