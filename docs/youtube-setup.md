# Set up YouTube upload

YouTube upload needs a Google Cloud project with the YouTube Data API v3 turned on and an OAuth client that lets
dalcy-ui upload to your channel. You make them once, in the Google Cloud console, with the Google Account that owns
the channel. dalcy-ui does not have the YouTube upload feature yet: the `--youtube-client` flag that reads the client
file and the sign-in button arrive with it.

The client signs in through dalcy-ui's HTTPS name under `tailscale serve`, so the redirect URI is:

```
https://box.example.ts.net/oauth/youtube/callback
```

Replace `box.example.ts.net` with your machine's name, the host that `tailscale serve` answers on, here and in every
step below. Google accepts a redirect URI only when it uses `https` (only `localhost` may use `http`), its host is a
name and not an IP address, and the name ends in a suffix on the public suffix list. The URI dalcy-ui sends must match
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

Clicking Publish app on the Audience page moves the project to In production. It still shows the unverified-app
warning, and Google's pages do not say whether the 7-day expiry ends. Personal mode has no 7-day expiry.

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
put it in the client file in place of the old one. A client holds at most two secrets.

## Daily upload quota

Each project can upload 100 videos a day. Uploads use their own quota, at 1 unit each, apart from the 10,000 units a
day that the other YouTube Data API calls share. The count resets at midnight Pacific Time. The Quotas page in the
console (<https://console.cloud.google.com/iam-admin/quotas>) shows what the project has used. More quota needs
Google's YouTube API Services Audit and Quota Extension Form.

Uploads from a project that Google has not audited can be public, unlisted or private.

## When Google refuses the redirect URI

Google can refuse the redirect URI when you save the client, or answer `redirect_uri_mismatch` at sign-in. A changed
redirect URI can take from 5 minutes to a few hours to start working, so wait before you decide that Google refuses it.

When Google keeps refusing it, report it to the dalcy-ui maintainers: dalcy-ui then has to sign in with a code typed
at google.com/device instead (Google's device flow), and needs a different client:

- Personal mode does not offer this client type, so use the [External, Testing](#external-testing) steps.
- In Data Access, add `https://www.googleapis.com/auth/youtube` instead of `youtube.upload`. The device flow does not
  offer `youtube.upload`. The `youtube` scope lets the token manage the whole YouTube account, not only upload.
- In Clients, click Create Client, pick TVs and Limited Input devices, name it and click Create. Keep its JSON file as
  in [Keep the client file](#keep-the-client-file).
