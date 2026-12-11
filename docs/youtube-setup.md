# Set up YouTube upload

YouTube upload needs a Google Cloud project with the YouTube Data API v3 turned on and an OAuth client that lets
dalcy-ui upload to your channel. You make them once, in the Google Cloud console, with the Google Account that owns
the channel. dalcy-ui reads the client with `--youtube-client` (see [Sign in](#sign-in)).

The client signs in through dalcy-ui's HTTPS name under `tailscale serve`, so the redirect URI is:

```
https://box.example.ts.net/oauth/youtube/callback
```

Replace `box.example.ts.net` with your machine's name, the host that `tailscale serve` answers on, here and in every
step below. Google accepts a redirect URI only when it uses `https` (only `localhost` or a loopback IP address may use
`http`), its host is a name and not an IP address (a loopback IP address is the one exception), and the name ends in a
suffix on the public suffix list. The URI dalcy-ui sends must match
the registered one exactly, including the trailing `/` or its absence.

## Create the project

Use a new project with the External audience and the In production publishing status. Google lets you authorize an
unverified app for your own use. [Google's personal-use verification exception][personal-use]

If you already created a Personal mode project such as `personal-mode-app`, leave the project and its client in
place. Google does not document whether Personal mode accepts the YouTube upload scope. A Personal mode project
cannot switch to External. Use the new project's client file for dalcy-ui. [Google's audience settings][audience]

1. In the Google Cloud console (<https://console.cloud.google.com/>), sign in with the Google Account that owns the
   channel and create a new project.
2. Turn on the API: open the API Library (<https://console.cloud.google.com/apis/library>), pick the new project at
   the top of the page, search for "YouTube Data API v3", open it and click Enable.
3. Open Menu, then Google Auth platform, then Branding. When it says "Google Auth platform not configured yet", click
   Get Started, and answer the steps in order:
   - App Information: an app name and your email as the user support email.
   - Audience: External. Internal is for projects in a Google Cloud organization.
   - Contact Information: the email address Google writes to about the project.
   - Finish: agree to the Google API Services User Data Policy, then click Continue and Create.
4. Open **Google Auth platform → Branding**. Under **Authorized domains**, add `dalcyhq.github.io` and your tailnet
   domain. For a callback host of `box.example.ts.net`, add `example.ts.net`. Use the full device hostname only in
   the client's redirect URI. [Google's domain rules][branding] · [Tailscale's DNS names][magicdns]

   Under **App Domain**, enter the three pages hosted by the dalcyhq organization. You can use these pages for
   this setup without hosting a site yourself.

   | Field | Value |
   | --- | --- |
   | Application home page | `https://dalcyhq.github.io/ui.html` |
   | Application privacy policy link | `https://dalcyhq.github.io/ui-privacy.html` |
   | Application terms of service link | `https://dalcyhq.github.io/ui-terms.html` |

   Save the Branding settings. Google documents Search Console ownership proof as part of brand verification.
   Solo use qualifies for the verification exception. Google's public help does not say whether the console
   can require ownership proof at the **Publish app** step itself.
   [Google's brand verification steps][brand-verification] · [Google's personal-use exception][personal-use]
5. In Google Auth platform, open **Data Access** and click **Add or Remove Scopes**. Select
   `https://www.googleapis.com/auth/youtube.upload` and `https://www.googleapis.com/auth/youtube.readonly`. If a scope
   is missing from the list, paste it into **Manually add scopes** and click **Add to Table**. Click **Update**, then
   **Save** on the Data Access page. Sign in again after adding the scopes.
   [Google's scope settings][data-access]
6. In Google Auth platform, open **Clients**, click **Create Client**, and choose **Web application**. Add the HTTPS
   callback above as the first entry under **Authorized redirect URIs** and click **Create**.
7. Click **Download JSON** in the client creation dialog while the secret is available. Install this JSON at
   `~/.config/dalcy-ui/youtube-client.json`, replacing any Personal mode client file there. See
   [Keep the client file](#keep-the-client-file).
8. In Google Auth platform, open **Audience**, click **Publish app**, then **Confirm**. Check that the status reads
   **In production** before signing in. [Google's publishing settings][audience]

Use the app unverified for your own channel. Google documents a limit of 100 users over the project's lifetime
when the unverified-app screen applies. In **Testing**, Google issues refresh tokens for the upload scope that
expire after seven days. Authorize after publishing to get a token without that Testing deadline. [Google's audience
settings][audience] · [Google's refresh token rules][refresh-tokens]

## Keep the client file

The client file holds the client secret. Keep it on the PC that runs dalcy-ui, outside the video folder and outside
`~/.claude` (Claude reads both), readable only by you:

```sh
install -d -m 700 ~/.config/dalcy-ui
install -m 600 /path/to/downloaded-client.json ~/.config/dalcy-ui/youtube-client.json
```

On WSL a browser on Windows saves the file to the Windows Downloads folder, which is under `/mnt/c/Users/<you>/
Downloads` in Linux. Delete the downloaded copy after the `install` above.

When you lose the secret, open the client on the Clients page and click Add Secret. Google shows the new secret once;
put it in the client file in place of the old one. Once dalcy-ui uses the new secret, disable the lost one on the same
page. A client holds at most two secrets: when it already has two, disable and delete one before you add another.

## Sign in

Start dalcy-ui behind `tailscale serve` with the client file, the redirect URI's host and your Tailscale login:

```sh
dalcy-ui --no-open --listen 127.0.0.1:8080 --allow-host box.example.ts.net --tailscale-user alice@example.com \
  --youtube-client ~/.config/dalcy-ui/youtube-client.json ~/videos/trip
```

dalcy-ui refuses to start when no `--tailscale-user` is given, or when the client's first redirect URI is not
`https://<an --allow-host name>/oauth/youtube/callback`. On the phone, tap YouTube beside Render video in Result, then
Sign in to YouTube. Use the Google Account that owns the channel. If Google shows "Google hasn’t verified this app",
check that the client is the one you just created, choose **Advanced**, follow the link to continue to your app, and
allow the upload permission. Google sends the phone back to a page that says the sign-in finished. Its link returns
to dalcy-ui, where the YouTube dialog shows the channel or why the sign-in failed. dalcy-ui
keeps the token in `$XDG_STATE_HOME/dalcy-ui/youtube-token.json` (`~/.local/state/dalcy-ui/` by default). Sign in to
YouTube again replaces it.

## Upload

Render video first, then open YouTube, fill in the title and tap Upload the rendered video. Privacy starts at private;
dalcy-ui always sends the privacy and the made-for-kids and paid product placement answers, so YouTube never picks
them. The line beside the button shows the bytes sent, then the video's link, or YouTube's reason when it refuses.
When it says to sign in to YouTube again, Google no longer accepts the saved token: sign in and upload again.

## Daily upload quota

By default each project can make 100 upload calls (`videos.insert`) a day, at 1 unit each. Uploads have this quota of
their own, `search.list` has another 100 calls a day, and the other YouTube Data API calls share 10,000 units a day.
The counts reset at midnight Pacific Time. The Quotas page in the console
(<https://console.cloud.google.com/iam-admin/quotas>) shows what the project has used. More quota needs Google's
YouTube API Services Audit and Quota Extension Form.

A project that Google has not audited can upload public, unlisted or private videos within the default quota.

## When Google refuses the redirect URI

Google can refuse the redirect URI when you save the client. When it saves the client, a new or changed redirect URI
can take from 5 minutes to a few hours to start working, and until then sign-in answers `redirect_uri_mismatch`. Wait
that long before you decide that Google refuses it.

If Google keeps refusing the redirect URI, report the error to the dalcy-ui maintainers. The YouTube sign-in in
dalcy-ui uses the Web application client and the HTTPS callback above.

[audience]: https://support.google.com/cloud/answer/15549945?hl=en
[branding]: https://support.google.com/cloud/answer/15549049?hl=en#app-domain
[brand-verification]: https://developers.google.com/identity/protocols/oauth2/production-readiness/brand-verification#authorized-domains
[data-access]: https://support.google.com/cloud/answer/15549135?hl=en
[magicdns]: https://tailscale.com/docs/features/magicdns
[personal-use]: https://developers.google.com/identity/protocols/oauth2/production-readiness/sensitive-scope-verification#personal-use
[refresh-tokens]: https://developers.google.com/identity/protocols/oauth2#expiration
