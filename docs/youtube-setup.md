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

## Pick the audience

There are two ways to set up the project. Use Personal mode unless one of its limits stops you.

| | Personal mode | External, Testing |
|-|---------------|-------------------|
| Who can sign in | Only the Google Account that created the project | Up to 100 test users you list |
| Sign-in lifetime | No 7-day expiry | Expires 7 days after you allow access |
| "Unverified app" screen | Not shown | Can be shown at sign-in |
| Device sign-in (for when Google refuses the redirect URI) | Not offered | Offered |
| Change later | Never: the project stays Personal | Can be published |

Google's pages do not say whether Personal mode accepts the YouTube upload scope, or a channel that belongs to a Brand
Account. If sign-in fails for either reason, set up a new project with External and Testing.

## Personal mode

1. Open the Personal mode onboarding page: <https://console.cloud.google.com/auth/overview/personal>. Sign in with the
   Google Account that owns the channel.
2. Pick "Create a new project". Google names it `personal-mode-app` unless you pick another project.
3. Under "Select an Application type", pick Web application. Add the redirect URI above to the authorized redirect
   URIs.
4. Accept the Terms of Service and click Continue.
5. The "OAuth client created" dialog shows the client ID and client secret. Click Download JSON before you close it,
   because Google never shows the secret again. Keep the file as in [Keep the client file](#keep-the-client-file).
6. Turn on the API: open the API Library (<https://console.cloud.google.com/apis/library>), pick the new project at
   the top of the page, search for "YouTube Data API v3", open it and click Enable.

Only the Google Account that created the project can sign in. Another account, even an Owner or Editor of the project,
gets the error `client_user_mismatch`.

## External, Testing

1. In the Google Cloud console, create a project, or pick one at the top of the page.
2. Turn on the API: open the API Library (<https://console.cloud.google.com/apis/library>), search for "YouTube Data
   API v3", open it and click Enable.
3. Open Menu, then Google Auth platform, then Branding. When it says "Google Auth platform not configured yet", click
   Get Started, and answer the steps in order:
   - App Information: an app name and your email as the user support email.
   - Audience: External. Internal is for projects in a Google Cloud organization.
   - Contact Information: the email address Google writes to about the project.
   - Finish: agree to the Google API Services User Data Policy, then click Continue and Create.
4. Open Audience. Under Test users, click Add users, enter the Google Account that owns the channel, and click Save.
   Leave the publishing status at Testing.
5. Open Data Access, click Add or Remove Scopes, add `https://www.googleapis.com/auth/youtube.upload`, and click Save.
6. Open Clients, click Create Client, pick Web application, add the redirect URI above under Authorized redirect URIs,
   and click Create.
7. Download the client's JSON right after Create, because Google shows the client secret only then and never
   again. Keep the file as in [Keep the client file](#keep-the-client-file).

### The 7-day sign-in

While the project is in Testing, Google ends each sign-in 7 days after you allow access, and the saved refresh token
stops working at the same time. dalcy-ui then has to sign in again, and Google shows the same screens as on the first
day: its sign-in, the "unverified app" warning when it applies (it also tells you that you are a test user), and the
request to allow uploads.

Clicking Publish app on the Audience page moves the project to In production. The 7-day expiry applies to sign-ins
made while the project is in Testing, so sign in again after publishing to get one without it. Until Google verifies
the app for the YouTube scope, sign-in can still show the unverified-app warning. Personal mode has no 7-day expiry.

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
Sign in to YouTube. Google shows its screens, then sends the phone back to a page that says the sign-in finished; its
link returns to dalcy-ui, where the YouTube dialog says "Signed in to YouTube." or why the sign-in failed. dalcy-ui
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

When Google keeps refusing it, report it to the dalcy-ui maintainers: dalcy-ui then has to sign in with a code typed
at google.com/device instead (Google's device flow), and needs a different client:

- Personal mode does not offer this client type, so use the [External, Testing](#external-testing) steps.
- In Data Access, add `https://www.googleapis.com/auth/youtube` instead of `youtube.upload`. The device flow does not
  offer `youtube.upload`. The `youtube` scope lets the token manage the whole YouTube account, not only upload.
- In Clients, click Create Client, pick TVs and Limited Input devices, name it and click Create. Keep its JSON file as
  in [Keep the client file](#keep-the-client-file).
