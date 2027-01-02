# Changelog

All notable changes to this project will be documented in this file.

## [47.0] - Unreleased

Back up first and plan a short downtime. Your scripts may need changes too: read **Before you upgrade**, at the end of this version.

### Features

- **A new sending engine, built with [Spectakl.dev](https://spectakl.dev).** Transactional emails, SMTP relay messages, automations, broadcasts and subscription confirmations now share one queue, and the logs say why an email did not leave. Its rules are proven with mathematical models: 142 requirements, more than 1,400 checks and 725,000 states explored, with servers that crash in the middle of a send or reach for the same email. We also planted 210 bugs in the models, and every one was caught. The bugs of the previous engine that this work fixes are listed under **Fixes**.
- **Fallback email providers.** When your provider goes down or reaches its cap, the next one takes over. Add up to three fallbacks each for marketing and transactional emails in **Settings** → **Email sending**. You need a Studio license or above, and a new key if yours is self-hosted and older than this version.
- **Sending caps and IP warm-up.** Limit what each provider sends per 24 hours and per month. To warm up a new IP, put its provider first with a low daily cap and raise it every few days: the fallback sends the rest. Caps need the same license and count transactional emails. An automation step that names its own integration ignores them.
- **Broadcasts that wait out an outage.** When no provider can send, a broadcast waits and goes on by itself, unless every provider has reached its monthly cap. The console shows a banner, and workspace owners get an email.
- **Blocked addresses.** A hard bounce stops every email to an address, except Supabase authentication emails. A spam complaint or five soft bounces in a row stop marketing emails. The contact's page gives the reason and has an **Unblock** button.
- **Send again.** A failed email can be sent again for 7 days, from its details. Broadcasts have their own **Retry failed**.
- **API, webhooks and MCP.** New routes: `suppressions.get`, `suppressions.lift` and `messages.relaunch`. New webhooks: `email.failed`, `email.expired`, `email.skipped` and `broadcast.finished`. New MCP tools: `get_address_blocks`, `lift_address_block` and `relaunch_message`.

### Improvements

- While a broadcast sends, its page shows the progress, the time left and how many recipients it did not reach.
- Logs and `messages.list` can be filtered by status and by the reason an email did not leave.
- `validity_duration` sets how long a transactional email can wait before it expires, from 2 minutes to 6 days. The default is 24 hours, or 15 minutes for Supabase authentication emails.
- Notifuse checks the signature of events from Amazon SES, SendGrid and Mailgun. Mailgun asks for its signing key when you add it, and the other two get theirs when you register the webhooks. Existing integrations keep working unchecked until they have a key.
- The rate limit of an email integration covers every email it sends except test emails, even across several Notifuse instances. When both kinds are waiting, two transactional emails leave for each marketing one.
- An SMTP integration can send several emails at the same time, which empties the queue faster. Set **Simultaneous connections** in its **Sending rate** panel, from 1 to 25. When the server turns an email away for now because too many connections are open, Notifuse slows down and tries again.
- Notifuse tells SendGrid not to add its own unsubscribe link.
- `broadcasts.get` and `broadcasts.list` give the header values of data feeds only to members and API keys that can edit broadcasts. The others get the header names. Canceling an invitation is now for workspace owners, like sending one.
- To turn on a per-recipient data feed, change its URL or test it with one of your contacts, you need read access to contacts, since the feed receives the contact's record. Broadcasts that already have a feed keep sending, and testing with a sample contact still works.
- Only an instance administrator (`ROOT_EMAIL`) can now set the host of `API_ENDPOINT` as the custom domain of a workspace. A workspace that already uses it keeps it.
- From 8 workspaces up, the home page and the workspace menu have a search by name or ID and show the last ones you opened. Workspaces are now sorted by name.

### Fixes

- A custom domain with a correct CNAME is no longer refused when the API hostname is itself a CNAME, or when the domain goes through another alias. The error message now says that DNS changes can take a while to show up.

Code reviews and formal models brought out these bugs in the previous engine. They became requirements of the new one, which we designed and checked in [Spectakl.dev](https://spectakl.dev).

- Calling `transactional.send` again with the `external_id` of a failed email answered as if it had been sent, and nothing left. The same call now sends a new email, and it does so for an expired one too. IDs used before this version stay taken.
- An email could be sent twice when an SMTP server answered on several lines, or when the database was slow.
- Emails waiting in the queue could still leave after a broadcast was paused or canceled.
- A broadcast in progress could overwrite a pause, an edit or an A/B winner picked by hand.
- After a pause, a resumed broadcast could wait up to 24 hours or leave some emails behind.
- A scheduled broadcast moved to a later date still went out at the earlier one.
- In an A/B test, the remaining contacts could get a random variation instead of the winner. A test with no opens or clicks to measure never picked one: the first variation now wins.
- An automation set to stop on a reply could still send its next email after the contact had replied.
- The cleanup of old data could delete a failed email while it was being retried, or the last email of a finished journey.
- Bounces, opens and clicks that arrived before Notifuse had recorded the email were lost.
- The SMTP relay refused messages for good when the database was slow or down. It now answers with a temporary error, so the sender tries again.
- `email.sent` also went out for emails the provider then refused. It now waits for the provider to accept the email.
- When two events arrived together for the same email, only the first one sent its webhook.
- A broadcast whose template named a deleted sender went out from the default address without saying so. You can no longer schedule it, and it pauses if the sender is deleted later.
- Automation emails that use a transactional template ignored unsubscribes and complaints.

### Before you upgrade

- Retry the failed recipients of past broadcasts first. This version cannot send again an email that failed before or during the upgrade.
- Let broadcasts that are sending, paused or in an A/B test finish, or cancel them, and wait for their last emails to leave the queue. While one remains, the upgrade stops without changing anything, and the log names it.
- Back up your databases, stop every instance, then start a single 47.0 instance. A workspace is unavailable while it is converted, which took about a minute for 10 million messages in our test. If the upgrade stops on a lock timeout, an autovacuum is probably running: start again once it has finished.
- Scheduled broadcasts are kept, and so are waiting automation emails that can still leave. The log counts the ones it ended, such as those more than 6 days old. Check your scheduled broadcasts afterwards: one that cannot be sent as it is, or is more than 24 hours late, is paused.
- **A broadcast now needs an email integration for transactional emails as well as one for marketing**, and it can be the same one. Subscription confirmations leave through the transactional one. Without it, people who join a double opt-in list get no confirmation email, and scheduled broadcasts wait, then pause after 24 hours.
- **Mailjet and SparkPost are no longer supported.** The upgrade deletes their integrations, so switch to another provider before you upgrade, in **Settings** → **Email sending** and in automation steps that name one of them. Otherwise those emails don't leave, and the contact's journey fails at that step. Templates that used one of their senders need a new one, or they go out from the default address. Unsubscribes and bounces that Mailjet or SparkPost report after the upgrade, for emails they already sent, are lost.
- Broadcast statuses: `processing` and `processed` become `sending`, then `completed` once every email is settled. The A/B statuses become `sending` too, with the step in `ab_phase`.
- Broadcast fields: `scheduled_at`, `audience_total` and `pause_cause` replace `schedule`, `enqueued_count` and `pause_reason`. `audience.exclude_unsubscribed` becomes `commercial`. `use_recipient_timezone`, `test_phase_recipient_count` and `winner_phase_recipient_count` are removed. A request that sets a schedule the old way, sends `exclude_unsubscribed` or turns on `use_recipient_timezone` gets a 400 that says what to use.
- To change the date of a scheduled broadcast, send it back to draft first. A broadcast that would start more than 24 hours late is paused.
- The duration of an A/B test is limited to 72 hours, and the upgrade reduces longer ones.
- `transactional.send` answers `pending` as soon as the email is queued: read the result in `messages.list` or from a webhook. A message has no `sent_at` until a provider takes it. You get a 503 with `Retry-After` when the engine is full or the workspace is being upgraded.
- The list statuses `bounced` and `complained` are gone, and the API refuses them. Those subscriptions become unsubscribed, so the contacts must subscribe again to get marketing emails. Addresses with a known hard bounce or complaint are blocked. Check the segments that use these statuses: a condition that selects them matches nobody, and one that excludes them matches everyone.
- `list.bounced` and `list.complained` are no longer sent and no longer start automations. Use `email.bounced` and `email.complained`.
- You can no longer delete an integration used for marketing or transactional emails, or change its provider. Add another one and select it first.
- `/api/tasks.*` no longer lists broadcasts, since the `send_broadcast` task is gone.
- Analytics: the `email_queue` schema and the `avg_test_recipients` measure are removed.
- **Simultaneous connections** replaces `EMAIL_QUEUE_SMTP_CONCURRENCY`. Keep the variable during the upgrade, which copies its value to every SMTP integration, 25 at most. It is ignored afterwards.
- `BROADCAST_DEFAULT_RATE_LIMIT` is ignored, and the default of `EMAIL_QUEUE_CONCURRENCY` goes from 10 to 25.

## [46.1] - 2027-01-01

### Improvements

- A username that is also the password, such as a Postmark server API token, now shows as `••••••••` in the system settings and the SMTP integrations. The audit log hides it too. Entering a new password updates it as well.
- Saved credentials are asked again when their server changes: the **Base URL** of an OpenAI or Firecrawl integration, the SparkPost endpoint, the SMTP host, and the SMTP and SSO settings of the instance. Test emails follow the same rule, and so does turning TLS off for SMTP. If `SMTP_PASSWORD` or `OIDC_CLIENT_SECRET` is set in the environment, change the server there too. Another path on the same host, or another SMTP port, keeps the saved credential.
- The console shows why the server refused to save or test an email provider.
- The system settings have a single **Save** button, in the bar that appears at the bottom of the panel once something has changed, as in the workspace settings. It also saves the data retention defaults, which had their own button. Changing only those defaults still does not restart the server.
- The dashboard can show the current calendar month, today included, and the previous one, in the workspace's time zone, next to the last 7, 30 and 90 days (#771).
- With an SMTP provider, the **Transactional** page shows delivery and bounce rates once the SMTP server reports these events to Notifuse, as the dashboard and the logs already did. It always showed a dash.

### Fixes

- The system settings can be saved again when environment variables turn the SMTP bridge on without a domain. The **Save** button did nothing in that case, so two-factor authentication could not be required from the console. When a field is wrong, the console now says so and scrolls to it.
- SendGrid: a bounce of type `blocked`, which is a temporary refusal, now counts as a soft bounce. A single one no longer marks the contact as bounced on its lists. Several in a row still do, as with any soft bounce.
- SendGrid: a webhook delivery is no longer refused as a whole when one of its emails, sent by another application of the same account, has a category.

## [46.0] - 2026-12-27

This upgrade needs a backup and downtime. Read **Before you upgrade**, at the end of this version, first.

### Features

- Contacts have an ID, and their email can be changed in the contact drawer or through `contacts.upsert`. Lists, messages, timeline, events, segments and automations follow the contact. The API takes `contact_id` wherever it took an email and returns it with contacts, messages, subscriptions, events and webhook payloads. `contacts.getByID` is new, templates get `contact.id`, and `contact.updated` carries `previous_email`. Unsubscribes, bounces and complaints stay with the contact and also block the address it left, whoever takes it next. An email queued for a contact that changed address or was deleted is not sent. After a contact is deleted, a later daily run erases whatever was still being written about them.
- Companies: a contact can be linked to several companies, with a role and one main company. A company has a name, an address, email domains and custom fields, and uses the contacts permissions.
  - Console: **All companies** on the **Contacts** page, the companies on a contact's sheet, a **Company** column on contacts, a contacts list filtered on one company from its page, and company columns in the CSV import. Name the custom fields in **Settings** → **Custom fields**.
  - Segments and the **Filter** node of automations can select contacts by company, main company or role. Automations can start when a contact's link to a company is added, changed or removed.
  - Email templates get the main company as `{{ contact.company }}` and up to 10 of them as `{{ contact.companies }}`. A contact may have none, so write `{{ contact.company.name | default: 'your team' }}`.
  - API: the `companies.*` routes and the `companies` field of `contacts.upsert` and `contacts.import`. `link_companies_by_email_domain` links imported contacts to the existing company that owns their email domain. Contact reads include companies, `contacts.list` filters by company, and webhooks can receive `company.*` events.
  - MCP: tools to list, read, create and update companies, and to link a contact to one or unlink it.

### Improvements

- An email already in the queue is no longer sent to a contact who has since unsubscribed, bounced or complained on its list. This covers broadcasts, and the marketing and blog emails of automations that have a list. A broadcast set to include unsubscribed contacts still reaches them. Emails queued before the upgrade are not checked.
- Webhooks can receive `template.created`, `template.updated` (each new version) and `template.deleted`, with the whole template in the payload, blog templates included.
- "Is set" on a nested key of a custom JSON field, such as `billing.plan`, now checks the whole path in segments and automations, and "is not set" also matches contacts whose field is empty. The upgrade recompiles existing ones.
- Custom field labels with accented letters can now use the full 100 characters.
- Each workspace has its own MCP URL, `<API_ENDPOINT>/mcp/<workspace ID>` (**Settings** → **AI** → **MCP**), so one assistant can connect several workspaces. That URL only reaches its workspace and only takes its API keys. Connectors on `/mcp` keep working.
- The console moves to `papaparse` 5.7.2, `es-toolkit` 1.54.0 and `htmlparser2` 12.0.0 (with `domutils` 4.1.2), and the builds of the console, the notification center and the web analytics SDK to `vite` 7.3.8 and 8.3.7, clearing their Dependabot alerts.
- A new contact can be added to lists from its creation form (#741).
- The AI assistant suggests current models: Claude Opus 5.6 and Sonnet 5.6, Gemini 4 Neon and Gemini Helium, GPT-6.3 Astra and GPT-6.2 Sol. A new integration starts on Claude Sonnet 5.6, Gemini Helium or GPT-6.2 Sol. Google has retired Gemini 4 Argon, the previous default, and answers its requests with Gemini 4 Carbon.
- A Supabase hook with no **Hook secret** saved now refuses every request. If you use both hooks, check that each one has its secret.

### Fixes

- SMTP relays can now send `"bounce_category": "hardbounce"` with `"event": "bounce"` to `/webhooks/email` to mark the message and the recipient's list subscriptions as bounced immediately (#753). With any other category, the soft bounce rules still apply.
- Activating, editing, pausing or deleting an automation could stop another from enrolling contacts if their IDs differed only in case or hyphens (#754). If several IDs share an old trigger, the upgrade pauses the live automations for review. A live automation without a trigger is left inactive: review its settings, then pause and reactivate it. The upgrade log lists the affected IDs.
- The AI assistant now calls OpenAI through its Responses API: recent OpenAI models, including the default one, refuse the assistant's tools on Chat Completions. A service set with a **Base URL**, such as OpenRouter or Ollama, still uses Chat Completions.
- The CSV import of contacts now has the **Full Name** field. An exported file lost that column when it was imported (#756).
- A `contacts.import` row with an invalid email or a field of the wrong type now fails with that reason and its email, instead of "email is required".
- The home screen icon on iPhone and Android now has a white background and a margin; iOS showed it on black with its edges cut off. The tab icon sits on a white tile. To get the new icon, remove the console from the home screen and add it again.
- The system settings now show the telemetry and update check settings set by the environment and lock their switches, like the other environment settings. They showed the stored value, so **Check for Updates** could look on while it was off.
- In the HTML of emails, `truncate` and `truncatewords` given a keyword argument, such as `{{ title | escape | truncate: 20, x: contact.bio }}`, now escape their result: written this way, a contact field could add markup to an email. Long `when` lists, an unclosed `[` and `strip_html` on a long text no longer slow down rendering. The rendering time limit now also applies inside a single tag, such as a long chain of filters or conditions (liquidgo v5.14.8).
- The API no longer returns the `encrypted_*` fields of integrations, replaced by `configured_credentials`, the list of those that are set, and refuses an encrypted value it did not store. A Firecrawl or SMTP OAuth2 integration can now be edited without typing its secrets again, and `contactLists.getByIDs` also requires read access to contacts.
- On a broadcast sent through an SMTP relay, the results now show the deliveries, bounces and complaints the relay reports (#755). The console said that SMTP could not track them.
- Sign-ups at a disposable mail domain, such as `yopmail.com`, are now ignored by the public form and `lists.subscribe`, as the documentation says. The filter compared the whole address with a list of domains and never matched.

### Before you upgrade

- Back up your databases, stop every instance of the previous version, and start a single 46.0 instance; start the others once it has finished. The upgrade converts every workspace to contact IDs while Notifuse is down: about 5 minutes per million contacts (with 5 million messages) on 4 vCPUs, one to two hours for 10 million contacts and 100 million messages, and two to three times longer on a small server.
- Each workspace database needs free disk space equal to what this query returns, plus 20%: `SELECT pg_size_pretty(sum(pg_total_relation_size(coalesce(p.relid, to_regclass(t.name))))) FROM unnest(ARRAY['contacts','contact_lists','contact_segments','contact_segment_queue','contact_engagement','contact_automations','automation_node_executions','automation_trigger_log','contact_timeline','custom_events','message_history','email_queue','inbound_webhook_events','web_sessions','web_pages','web_goals','data_retention_erasure_queue','contact_opt_out_hashes']) AS t(name) LEFT JOIN LATERAL pg_partition_tree(to_regclass(t.name)) AS p ON p.isleaf;`
- The upgrade checks every workspace first and stops without changing anything if one is not ready. The log says what to fix, with the previous version: a broadcast still sending, paused, in an A/B test or with queued emails; contacts sharing an `external_id`; a segment whose conditions no longer compile.
- If the upgrade stops after it has started converting workspaces, do not go back to the previous version. Fix the cause in the log and start 46.0 again, or restore the backup.
- List subscriptions, segment memberships, automation journeys, timeline entries and custom events left at an address that no contact holds are deleted. The unsubscribes, bounces and complaints among them are remembered. Queued emails whose address does not exactly match a contact are removed, and the upgrade log says how many. Message history is kept.
- An `external_id` now belongs to one contact. When the `id`, `email` and `external_id` sent designate different contacts, `contacts.upsert`, `transactional.send` and `lists.subscribe` answer 409 and `contacts.import` refuses the row. A new `email` sent with a contact's `id` or `external_id` now changes that contact's email instead of creating a contact.
- `lists.subscribe` ignores the `external_id` sent by a public form, a signed link or an API key without write access to contacts. Give the key that access to keep storing it.
- `customEvents.import` now creates the contact of a new event when it does not know the email, which can trigger webhooks and automations.
- Updating a custom event by email no longer moves it to another contact. An event already stored stays with its contact, even if someone else holds that email. To move it, send the other contact's `contact_id` with a newer `occurred_at`.

## [45.1] - 2026-12-07

### Improvements

- A new **Settings** → **Integrations** → **Email sending** page holds the email providers, the role each one sends for, the DKIM keys and email tracking. **Domains** and the tracking settings of **General** moved there, and Supabase and Zapier are now under **Apps**. Old links to these pages still work.
- Opened from a confirmation or unsubscribe link, the notification center shows the list it asks about only in its question, with the contact's other lists below it. The list comes back below once the question is answered (#718).
- Security: public sign-up forms can be protected with a captcha, Cloudflare Turnstile, in **Settings** → **Security** → **Captcha**. Most visitors have nothing to do. Blog pages are protected with no theme change. Before turning it on, add the tag shown there to your sign-up forms on other sites. A confirmation email is now resent to the same address at most once every 10 minutes, a list named twice in one sign-up counts once, and blog themes created from the default one have a hidden field that turns bots away.
- A cancelled or failed broadcast can now be deleted from its **…** menu, in the list and on its page, once none of its emails is still being sent. The emails already sent and their logs are kept. Deleting a broadcast is confirmed in place, without typing its ID (#499).
- The SMTP bridge keeps a client signed in when it greets again with `EHLO` after authenticating.
- The notification center is now available in Czech and Slovak, and Slovak can be added to a workspace's languages (#708).
- Each instance now publishes the OpenAPI document of the API it runs at `<API_ENDPOINT>/api/openapi.json`, with its own version and address, so client generators and API tools can read it from the instance (#724).
- The API reference now covers lists, segments (with their condition trees), automations (with the settings of each step) and list memberships: creating, updating, deleting and reading them, activating and pausing automations, and removing a contact from a list without unsubscribing them.
- The console opens faster: it loads each page when you first visit it, instead of the whole console at once.
- The console loads faster: the server sends its files compressed, and the browser keeps them in its cache until an upgrade changes them. A script, stylesheet, font or bundled image of the build missing after an upgrade now answers 404 instead of the console page.
- On a phone, the console opens a mobile view, read only: the dashboard, the broadcasts, the contacts, the message logs, the transactional notifications, the automations and web analytics, with a bottom bar and a menu to switch workspace, change language or open the full console. Other pages say they are for a computer. The console can also be added to the iPhone home screen and opens without Safari's bars.

### Security

- The SMTP bridge moves to `go-smtp` 0.25.1, which restores its line length limit after each chunk of a `BDAT` transfer, so a signed-in client can no longer exhaust the server's memory.
- The server is now built with Go 1.26.11 and `golang.org/x/net` 0.62.0, which fix a crash in its HTTP/1 server and slow HTML parsing on crafted input. Building from source now requires Go 1.26.11 or later; if a Docker build stops with “go.mod requires go >= 1.26.11”, run it again with `--pull` (for example `docker compose build --pull`).
- The console moves to `dompurify` 3.5.1, which closes two `SAFE_FOR_TEMPLATES` bypasses on reparsed HTML.
- The build tooling of the console, the notification center and the web analytics SDK moves to `minimatch` 11.0.10, `cross-spawn` 7.1.2, `ws` 8.23.1, `terser` 5.51.4 and `@rollup/plugin-commonjs` 29.1.0 (dropping `glob`), clearing the open Dependabot and `npm audit` advisories. None of them runs in the shipped app.

## [45.0] - 2026-11-27

### Before you upgrade

- With several Notifuse nodes, stop all but one before upgrading. In each workspace, the upgrade clears the empty and duplicate `external_id` keys of the message history and builds a unique index on it. Sending waits meanwhile. If a send already holds the table, the upgrade gives up after 5 seconds and runs again at the next start, so plan it outside a large send.

- `lists.subscribe` no longer brings back a contact who unsubscribed from a list: it leaves them unsubscribed and sends nothing. If your integration re-subscribes contacts on purpose, add `resubscribe: true`. `contactLists.updateStatus` answers 409 to a status change out of an opt-out unless it carries the same flag.

- The file manager lists, uploads and deletes files through the API, and the browser sends each upload straight to the bucket through a short-lived signed URL, so the storage credentials stay on the server. Members see the files with any access to Templates or the Blog, and need write access to one of them to upload or delete; only owners change the storage settings. The bucket's endpoint must now be reachable from the Notifuse server as well as from browsers, its CORS rules need only `GET` and `PUT`, and a selfhost_s3 server must run v1.4 or later. The server refuses an endpoint on a private address unless `FILE_STORAGE_ALLOW_PRIVATE_HOSTS=true`, which a bucket on your own network (MinIO, selfhost_s3) needs.

- `analytics.query` no longer returns the generated SQL and its values (`meta.query`, `meta.params`) or `meta.executionTime`, which was always 0. `analytics.schemas` no longer returns the SQL of each measure and dimension.

- Some API calls answer differently. `broadcasts.delete` answers 409 for a broadcast that is scheduled, paused, in an A/B test or still has queued emails. A refused action on a broadcast, blog post, segment, automation or transactional notification answers 409, 404 or 400 instead of 500. `analytics.query` returns at most 50,000 rows, stops after 60 seconds and answers 413 to a body over 1 MiB. See Fixes below.

### Features

- Claude, ChatGPT, Cursor and other MCP clients can read and work in a workspace at `<API_ENDPOINT>/mcp`. They connect with an API key and get exactly its access; claude.ai and ChatGPT ask for the key on a Notifuse connection page. Owners turn MCP off per workspace and see the connections in **Settings** → **AI** → **MCP**, and `MCP_ENABLED=false` turns it off for the instance.

- Two-factor authentication with an authenticator app, and ten single-use recovery codes. Each person turns it on in **Account security**, from the account menu. The root user can require it for the whole instance in **System settings** → **Security**, or with `REQUIRE_TWO_FACTOR=true`, and can reset it for someone who lost their phone. Sign-ins through single sign-on and API keys are not affected.

- Data retention deletes old data on a schedule. In **Settings** → **Data retention**, a workspace owner sets how long to keep inactive contacts, message history, the contact timeline, custom events, automation history, web analytics and provider events, and the root user can set defaults for every workspace. A change that deletes more waits 7 days and the owners get an email. The segment condition "will be deleted as inactive within N days" lets an automation ask those contacts to stay before they go. Setting a policy needs an Enterprise licence.

- When a contact is deleted, the lists they unsubscribed from, bounced on or complained about are kept for 3 years as a keyed hash of their address, with nothing else. If the address comes back through an import, an upsert or a form, those statuses are put back, so a deleted contact is not mailed again against an opt-out. `contacts.delete` takes `forget_opt_outs: true` to keep nothing, and the console's delete confirmation offers the same choice.

- Custom branding, with an Agency or Enterprise licence. In **System Settings** → **Branding**, the root user sets the instance's name, logo, icon and sign-in background image, and can hide the Help menu. The console and the system emails then show this identity in place of Notifuse's.

- SMTP integrations can sign their emails with DKIM. Add the sending domain in **Settings** → **Domains** and publish the TXT record shown: signing starts once Notifuse finds it.

- A broadcast's results now list its recipients under the funnel. Clicking a step (**Opened**, **Clicked**, **Bounces**…) shows who reached it, latest first, and `messages.list` gains `order_by` and `order` to sort by one of a message's dates.

- The web analytics dashboard opens with an Automated traffic card. It counts the sessions that load a page and never send a second signal, which is how crawlers, AI agents and headless browsers behave. The card shows their share of all sessions, its change since the comparison period, and the landing pages, browsers and countries they come from. The new Traffic Type dimension (`human` or `automated`) filters any report, and `analytics.query` gains the `automated_sessions` and `automated_share` measures. The demo workspace now has automated traffic too, with one overnight crawl.

- `lists.subscribe` and `contactLists.updateStatus` accept `resubscribe: true` to bring back a contact who unsubscribed from a list: they become active with no confirmation email, and the audit log records it. Without the flag, `lists.subscribe` now leaves an unsubscribed contact unsubscribed and sends nothing, where it used to set them to pending with a confirmation email and make them active on a second call. If your integration re-subscribes contacts on purpose, add the flag. In the console, a list row on the contact page offers Re-subscribe, which can also clear a bounce once the address works again.

- After unsubscribing from a list in the notification center, the confirmation banner names the list and offers **Resubscribe** to undo a mistaken click. On a private list, the undo uses a short-lived signed token (30 minutes) and also stays available on the list's row during the same session after a manual unsubscribe, while private lists left earlier remain hidden on the preferences page. Re-subscribing records a `list.resubscribed` event in the contact timeline and webhooks.

### Improvements

- Links in emails to the notification center and the web version no longer go through click tracking. Opening them no longer counts as a click or an open and no longer starts automations triggered by a click; unsubscribes are still counted.

- TimeScore, Bounce Rate, scroll depth, pages per session and median page duration now leave automated traffic out, while Sessions and pageviews still count it. The per-page measures `page_duration` and `page_scroll` still include it. A site that crawlers or agents visit often gets a higher TimeScore and a lower Bounce Rate than before, past periods included, because the rule applies when a report is read.

- The live web analytics view finds active sessions through a new index on `web_sessions` instead of reading the month's sessions every 10 seconds. Visits keep being recorded during the upgrade: the web analytics maintenance builds the index in the background a few minutes after Notifuse starts, one monthly partition at a time.

- The AI models (Anthropic, OpenAI, Gemini) and Firecrawl moved from **Settings** → **Integrations** to **Settings** → **AI** → **Assistant**.

### Security

- `automations.get` and `automations.list` no longer return the secret of webhook nodes to members and API keys that cannot edit automations. The secret is the token Notifuse sends to the webhook's URL.

### Fixes

- The unsubscribe link of an email (`{{ unsubscribe_url }}`) and the double opt-in confirmation link (`{{ confirm_subscription_url }}`) open a page that asks the contact to click. Email security scanners open every link of an email in a browser, so they unsubscribed and confirmed contacts on their own (#704).

- Two `transactional.send` calls with the same `external_id` that arrive together no longer both send. One email goes out, and both calls get its message ID. On upgrade, an `external_id` held by several messages stays with the oldest one, and an empty `external_id` counts as no key. With several Notifuse nodes, stop the others before upgrading: the upgrade briefly locks the message history and gives up after 5 seconds.

- Two calls that create the same contact at the same time, such as two `contacts.upsert` or `transactional.send` calls for a new address, no longer fail with a 500 on the second one. The second call now updates the contact the first one created.

- Segments could stop updating on their own. After four failed runs in a row, the task that recomputes a workspace's segments as contacts change, or the one that rebuilds date-based segments each morning, stopped for good, and segments then changed only on a manual rebuild. These tasks now keep retrying, and the first task run after the upgrade restarts any that stopped or were deleted.

- Nothing re-subscribes a contact who opted out of a list any more. An automation's add-to-list step and `contactLists.updateStatus` could set an unsubscribed contact back to active, and the console could also revive a bounced or complained one. The add-to-list step now leaves them as they are and says so in its output, and a status change out of an opt-out returns 409. A form post with the address of a contact who unsubscribed no longer sets them to pending: it only sends the list's confirmation email, whose link brings them back.

- Deleting a contact now erases what it left behind: their automation journeys and the log of the "once" automations they entered, the cc, bcc, subject, attachments and error texts of their messages, the bounce diagnostics of their webhook events, and the webhook deliveries that carry their address (the `contact.deleted` and `segment.left` deliveries the deletion sends are kept). Attachment files only they received are deleted. The step statistics of automations no longer count deleted contacts.

- A custom event sent with capitals in its address (`Bob@Example.com`) is now stored under the lowercase address, like contacts, so it reaches the contact's timeline, segments and automations, and is erased with the contact. The API returns the lowercase address. Events stored before 45.0 keep their case, and listing events by address finds them as well as the new ones.

- SMTP senders on an internationalized domain (`news@bücher.de`) now go out in ASCII form. Notifuse sent raw UTF-8, which strict mail servers refuse.

- The Gmail app on iOS no longer shows a broken-image icon at the bottom of emails with open tracking. The tracking pixel was a PNG with truncated pixel data, which Gmail could not display; it is now a valid transparent PNG. Opens were recorded correctly all along.

- The API no longer answers 500 when a broadcast, blog post, segment, automation or transactional notification refuses a request. An action the object's status does not allow, such as scheduling a broadcast that is no longer a draft or publishing a published post, answers 409 with that status; an ID or slug already taken answers 409; an unknown object answers 404; an invalid segment answers 400. Two pauses, resumes or cancellations of the same broadcast sent at the same time no longer both go through.

- Deleting a broadcast whose emails were still queued let them go out after the broadcast was gone, or left paused ones in the queue for good. `broadcasts.delete` now answers 409 for such a broadcast, and for one that is paused or in an A/B test, and asks you to cancel it first. A scheduled broadcast also answers 409 until you unschedule it, which removes its send task.

- An expired session now answers 401 and a refused one 403 on every workspace route. Some routes answered 500 or 502, and the contact timeline and message history answered 401 to a database error, which signed the console out.

- `broadcasts.list` no longer repeats or skips broadcasts created at the same instant when it pages: they are ordered by creation date, then by ID.

- `contacts.list` no longer answers 500 when asked for the page after a contact whose email contains `~`. The cursor joins a date and an email with that character, and the email's own `~` broke it.

- A `lists.subscribe` call that leaves the contact unsubscribed, bounced or complained on every list it names no longer updates the contact. Before, it saved the contact fields from the request and changed `updated_at` even though it subscribed no one.

- Transactional emails and double opt-in confirmations now record their template version in the message history, as broadcasts and automations do. It was always 0, which left their template's name out of the contact timeline.

- More of the console now shows in its language. The email editor's block names (in the structure tree, the breadcrumb, the block library and the settings panel), the email AI assistant's step lines, the web analytics dimensions, fields and measures, country names, the automation canvas cards and the automation save errors were in English in every language. The preview's **Open** button on a broadcast now reads as a verb in French, and a contact's last activity shows the provider event as a translated status (**Delivered**) instead of `Email · delivered`.

- The Japanese console now uses one word for each thing: contacts are コンタクト on every screen (some said 連絡先), goals ゴール, integrations 連携, unsubscribing 購読解除, the SMTP bridge SMTPリレー, web analytics Webアナリティクス and telemetry テレメトリー, and Japanese text no longer puts a space before or after a Latin word or a number. Three labels that shared one translation now have their own: sending a broadcast now reads 今すぐ (it read 現在, "current"), the source of an incoming webhook reads 送信元 (it used the web traffic source's 流入元), and the region in the web analytics settings reads 地域 (it used the AWS region's リージョン).

- The analytics measures for sending and completed broadcasts (`count_sending`, `completed_broadcasts_count`) looked for statuses broadcasts never have, so they returned 0. The recipient measures failed with an error and now count the emails queued by processed broadcasts, leaving out those sent before 21.0, which recorded no count. `count_with_ab_test` counts every broadcast with A/B testing on.

- The contacts analytics schema no longer lists `count_active`, `count_unsubscribed`, `count_bounced` and `count_with_source`. They read columns the contacts table doesn't have, so every query on them failed.

- In the `automation_node_executions` analytics schema, `count_skipped` now counts skipped emails, where it always returned 0. `count_completed` leaves them out, along with the steps that recorded an error, which the new `count_errors` counts. `count_failed` counts each failed attempt once. A failure recorded from 45.0 on carries the type of the step that failed; earlier ones keep `trigger`.

- The `email_queue` analytics measure `count_retryable` no longer counts emails given up on after one attempt. The new `count_paused` counts the emails of paused broadcasts.

- The web analytics `page_entry_type` dimension, the contact timeline and segments no longer count the first page of each browser tab as a landing page. In the timeline and segments, pages recorded before 45.0 keep the old value.

- An analytics query with a granularity and a date range given as a date and time (`2026-11-20 08:30:00`) or in RFC 3339 no longer fails with `failed to parse start date`. An hourly series that ends on a date now runs to the last hour of that day.

- An analytics time series with more than 50,000 periods (years by the hour, for example) now answers 400. The server used to build every period in memory first, so one request could use up its memory.

- On an analytics time series with a date range, `order`, `offset` and `limit` now apply after the empty periods are filled. Rows cut by the limit used to come back as zeros, the order was lost, and the offset started again from the first period. A series grouped by a dimension reads only the groups that hold the requested rows, and answers 400 if those groups still hold more than 50,000 rows.

- `analytics.query` returns at most 50,000 rows and stops a query after 60 seconds. A query without a limit that would return more answers 400, and a request body over 1 MiB answers 413.

- `analytics.query` answers 400 with what to change where it answered 500 with the database's error: a dimension in `timeDimensions` that is not a time, an operator the dimension's type does not take (`contains` on a number), text compared with a number, a value the column cannot read. The `Local` timezone is refused, and an empty timezone means UTC.

- `analytics.query` refuses a measure in `filters` and says to put it in `having`. Such a filter used to fail, or for some measures compare the raw column and return a wrong number.

- The `contains`, `startsWith` and `endsWith` analytics filters and their negations match `_` and `%` as written. A filter on `spring_sale` also matched `springXsale`.

- On a PostgreSQL server whose time zone is not UTC, web analytics reports in UTC placed sessions and goals in the server's hours and days (`hour_of_day`, `day_of_week`, `day` and the like). The **Traffic by day and hour** heatmap was shifted by the server's offset.

- The `set` and `notSet` analytics filters on `contact_email` now find identified and anonymous visitors. They matched every session and no session.

- The analytics date filters (`inDateRange`, `notInDateRange`, `beforeDate`, `afterDate`) now read dates in the query's timezone, and a date as the end of a range covers that whole day. They read dates in the database's time zone and stopped at the start of the end date.

- In an analytics time series, a period with no data now gives medians, rates and averages `null` instead of 0. Counts and sums still give 0.

- A date range that ends on a date now includes the last millisecond of that day. An hourly series over a single day with no data now has all the day's hours instead of one, and on the day the clocks go forward it no longer shows the skipped hour as an empty one.

- Web analytics goal value totals no longer drift on large sums: 100,000 goals of 19.99 added up to 1,999,836.6 instead of 1,999,000.

- An analytics query can sort by its time dimension, and several `order` keys sort in the order the query lists them. Sorting by a dimension the query does not group by answers 400 instead of 500.

- An analytics query with more than one time dimension answers 400. The gap filling dropped rows when there were two.

## [44.0] - 2026-11-19

### Before you upgrade

- Notifuse now refuses to start on PostgreSQL older than 17, the version it is tested on, and says which version it found. Upgrade the database server before upgrading Notifuse.

- `compose.yaml` moves to PostgreSQL 18: an installation on PostgreSQL 17 is upgraded by its next `docker compose up -d`, after a copy of its data to the `postgres-upgrade-backup` volume, which needs free disk space for the data plus 10 % (without it, the upgrade stops before changing anything). Every variable of `.env` now reaches Notifuse, not only those the file names: remove stale settings first. PostgreSQL is now published on 127.0.0.1 only. See the `compose.yaml` Feature below and Self-hosting › Upgrading PostgreSQL.

- The upgrade to 44 builds indexes on the message history, removes the instance's own links from the click statistics and recompiles the segment queries; sending and tracking wait meanwhile, about a second per 2 million messages when the table fits in memory, longer otherwise. Plan the upgrade outside a large send.

- Liquid outputs in the HTML of emails are now HTML-escaped. Data meant to be HTML, such as a feed holding an HTML block, needs the new `raw` filter (`{{ global_feed.html | raw }}`), and `{{ bio | newline_to_br }}` becomes `{{ bio | escape | newline_to_br }}`. See Security below.

- Liquid follows Shopify Liquid on more templates: `{% for pair in hash %}` loops over the key-value pairs of an object, `case` renders every `when` that matches, a decimal divided by zero writes `Infinity`, and very large integers stay exact. A filter missing an argument it requires (such as `{{ name | replace }}`) is now an error, as any filter error: an email is not sent, and a blog page leaves it empty. Malformed Liquid (such as an unclosed `[` or a trailing `.` in `{{ }}`) now renders as in Shopify Liquid. Notifuse renders Liquid with liquidgo v5.14.6.

- An email whose Liquid would write a "Liquid error: ..." text in the message is no longer sent: the send fails, and the preview and the test send show the error. In practice this is a comparison of a text with a number, such as `{% if contact.custom_string_1 >= 10 %}` when the field holds "12" ("comparison of String with 10 failed"), an unknown operator (`=` for `==`), or a filter that fails, such as `{{ total | divided_by: count }}` when `count` is 0 ("divided by 0"). A missing field is no error, and display conditions never cause one. `transactional.send` and `broadcasts.sendToIndividual` answer such a send with a 422 that carries the error, instead of a 500 that named nothing.

- If you set `email.text` through the API: it was stored and never sent, and is now sent as the email's text version. It is checked when the template is saved (Liquid syntax, 64 KiB at most, 400 otherwise), for the default language and for each translation the request sends; a save without `translations` keeps the stored ones as they are, unchecked unless it changes the template's channel. The text is rendered with Liquid, so a literal `{{` needs `{% raw %}`.

- The `/v/` path is now reserved for web versions: on a blog's custom domain, a blog category whose slug is `v` is no longer reachable, and a new category cannot take it. Rename such a category before upgrading.

- Testing an email provider (`email.testProvider`) is reserved to workspace owners, like creating and editing integrations. The console already offered it to owners only; an API key or a member calling it now gets 403.

- Segment memberships change after the upgrade: memberships of deleted contacts are removed, segments with relative dates drop the contacts that no longer match, and filters on custom JSON values now match as written. Automations and webhooks that react to a contact leaving or joining a segment receive those changes at once. See Fixes below.

### Features

![The Notifuse email editor](https://www.notifuse.com/docs/images/email_editor.png)

- The workspace list tells the root user and workspace owners when a newer Notifuse version is available, with what each missing version brings and what to do before upgrading; a version that fixes a vulnerability is shown in red and cannot be dismissed. `CHECK_FOR_UPDATES=false` turns it off.

- Emails sent by an automation can use the event that started the journey, as `{{ trigger_event }}`: a custom event's properties (`{{ trigger_event.properties.items }}`), the list or segment the contact joined, or the link clicked. Journeys that started before the upgrade have no event.

- Creating a template starts from a gallery of 15 ready-made emails (verification code, receipt, order confirmation, abandoned cart, newsletter…) written in the workspace's language, from one of your templates, or from « Simple », a logo, a paragraph and the footer.

- A scheduled broadcast that has not started sending can go back to draft, with the new `broadcasts.unschedule` API endpoint and « Back to draft » in the console. It keeps its date, and can be edited and scheduled again. Once its sending has started, the request is refused: cancel it instead.

- Contacts, lists and segments share one page in the console, with your lists and segments in a side rail; the Lists page now opens it. A contact opens in a sheet with its own link: move through the table with J and K, edit fields in place, and see its key figures, its activity day by day in sentences, each message with its journey (delivered, opened, clicked) and the email sent, and its web visits, each visit with its pages and goals (a very long one says it shows only its first). The contacts table is denser, keeps each row on one line (its first lists and segment, then « +N » naming the others) and counts the contacts it shows at its foot. « Filter » picks a field by group and shows each filter as a pill that says how it matches (« Country contains FR », « Opens tracking consent is Granted »). A selection replaces the toolbar with its actions. A segment view says what defines it, its goals and activity conditions included, with Recompute and Edit segment beside it; the ⋯ menu of every view gathers Bulk update, Displayed columns and Manage custom fields. Importing a CSV shows each column with sample values, lists the imports this browser can resume, and counts the contacts created and updated; its failed rows download as a CSV. Bulk update lets you pick the email column, counts duplicates and invalid addresses before it starts, and retries the addresses that failed.

- The blog page in the console lists posts with a tab per status, scheduled posts included, and their counts, a title search, and each post's views over 30 days once the web analytics script is in the blog's theme. Categories show their post counts in the side rail, with a menu to edit or delete them.

- The file manager in the console shows your folders as a tree with their file counts, lists files as a table or a grid with their dimensions, and previews the selected file beside the list, with its own link. Files can be searched across folders. The file picker shows the chosen file's name, dimensions and size before you insert it.

- The Logs page shows the tabs you may open, and the Logs menu entry appears with any of them, the audit log included. Messages show the last 24 hours by default, with counts by status you can click, a search by email or message ID, a filter by origin (newsletter, automation, transactional) and the journey of each message; a message opens in a side panel with its events, the content sent and its data. Incoming webhooks can be filtered by provider, and an event opens with its raw payload. The audit log reads as sentences, such as "Invited ann@example.com", filtered by period, actor, resource, action or outcome, with its filters kept in the link. An outgoing webhook delivery opens in a side panel with its response and payload.

- Automations can start when a contact clicks a specific link, with the new "Clicked a link" trigger (`email.link_clicked`). It starts the first time a contact clicks each link of an email, and can be limited to links containing some text, to one broadcast or to one template. Its broadcast and template filters take at most 64 characters. A click on an email the automation sent itself does not start it again. Clicks made before the upgrade, and clicks on links in emails sent before 42.2, do not start it; a link clicked before the upgrade starts it on its next click. The new event does not count toward the monthly event usage.

- The per-link statistics of a broadcast open the message log on the emails where that link was clicked, so you see who clicked it. The message log takes the same filter (`clicked_url`, with `broadcast_id`) through the console and the API.

- The analytics API splits message history by what sent each message, with the new `origin` dimension (`broadcast`, `automation`, `transactional` or `other`, the values of the `messages.list` filter).

- The analytics API gives when each transactional notification last sent successfully, with the new `last_sent_at` measure of message history, and `messages.list` filters by `transactional_notification_id`.

- The API counts the recipients of a broadcast audience before it is sent, with the new `broadcasts.estimateAudience`. `broadcasts.list` gives the number of broadcasts in each status (`with_status_counts`) and keeps the ones started from a date (`started_after`), and the message history analytics take `opened_at` and `clicked_at` as time dimensions. In the console, broadcasts get a new list with status tabs, a search and their 30-day results, a detail page with the funnel, opens and clicks per hour (per day over 30 days), the A/B test and the clicked links, and a one-screen editor that saves as you type, previews the email and checks everything before sending.

- The API gives the statistics of each step of an automation, over a period or all time, with the new `automations.nodeStats`: visits (each time a journey reached the step, a loop counting each time round), results, the path each split took, the journeys waiting or retrying there, and for email steps the messages sent, delivered, opened and clicked. `automations.list` gives each automation's journeys by status (`with_journey_counts`), `messages.list` filters by `automation_id`, and the message history analytics split by `automation_id`. In the console, automations get a list with status tabs, a search and their journeys, completion and open rates, and the editor becomes a full-screen canvas that opens at 100 % on the trigger: read-only while live, warning before you leave unsaved changes, with a Stats switch on the canvas that shows each step's results over the last 7 or 30 days or all time, each split's share on its link, and in the step's panel with the email's preview; laying the steps out leaves more room under a step that branches.

- The new `messages.count` API endpoint counts messages by status for the same filters as `messages.list`, which also takes `origin`, `created_after` and `created_before`; `inboundWebhookEvents.list` filters by `source`.

- The API counts what uses each template with the new `templates.usage` endpoint (broadcasts that may still send, counting only the winning variation once an A/B test has one, transactional notifications, automations and double opt-in lists), and lists them for one template (a `template_id` that is not valid UTF-8 or holds a NUL byte answers 400). It counts posts by status and category with the new `blogPosts.counts` endpoint; `blogPosts.list` lists the posts still to come with `status=scheduled` and searches titles with `search` (400 for a search that is not valid UTF-8 or holds a NUL byte); `workspaces.members` returns each member's `name`.

- Text blocks of the visual email editor can hold real headings, H1 to H6, chosen from the text style menu of the toolbar, so that screen readers can list and jump between an email's sections (#485). A level that skips one after the heading before it is marked in the menu, on the block and above the preview, without being refused. The look of each level is set once in Default attributes > Headings and written onto every heading of the email, for every mail client.

- Blocks of the visual email editor can now be sent only to some recipients, with a display condition on the email's data, such as "`order.total` is greater than 100" or "`contact.custom_string_1` equals `vip`" (#395). Add it at the top of a section, text, image, button or other block's settings, where its result with the test data shows; the preview hides the blocks it would hide. Columns and groups cannot have one. Through the API, a block of `visual_editor_tree` takes it as `display_condition`. The MJML export writes conditions as Liquid; importing that file back into the visual editor drops them.

- The visual email editor sets the space between the columns of a section (Column gap, MJML 5's `gutter`), a border on social icons, for one icon or for the whole social block, and whether a social block lays out its icons in a row or a column. The canvas shows the font, border and spacing a social block gives its icons, as the email does, and a border radius written as text, such as `50%`, stays readable in its field.

- Every email now includes a plain-text version, for mail clients that show text only and for better deliverability. By default it is generated from the HTML at every send, its links tracked like the links of the HTML. In the template editor's new Text version mode, and in the MJML editor's Text version tab, you can instead write your own, starting from the automatic version, with Liquid like the subject, for the default language and for each translation; a language without its own text gets the automatic version. A custom text is sent as written: its links are not tracked, and a marketing template's text should keep `{{ unsubscribe_url }}`, which the editor reminds you of. A custom text that cannot be rendered at send time is replaced by the automatic version. The template preview shows the text sent and where it comes from, and `templates.compile` returns it as `text`, with `text_source` and `text_error`. A custom text is at most 64 KiB, at save and in `templates.compile`.

- Broadcast and automation emails can link to their web version with `{{ view_in_browser_url }}`, for recipients whose mail client renders the email badly. The page shows the email as it was sent, in the language it was sent in, with the template version and the data of that send. Viewing it records no open and its links record no click; they keep their UTM parameters. With click tracking on, the click on the link in the email itself counts as a click. Only emails whose template uses the variable have a web version; transactional, double opt-in and broadcast test emails leave it empty. Deleting the template takes its web versions down, and so does deleting the contact. The link signs the domain it was sent with, and the page opens there and on the API endpoint only, which keeps another workspace's custom domain from showing it. The API endpoint shows every workspace's web versions, and workspaces that already share a custom domain show each other's on it. After a workspace changes custom domain, its old links keep working while the old domain points to Notifuse, and stop within a few minutes of another workspace taking it; a redirect keeps them working only if it goes to the API endpoint. Behind a reverse proxy, forward the original `Host` or set `X-Forwarded-Host` or `Forwarded`, which is then the only host the request is judged on; a proxy that sends the API endpoint's host as `Host` turns the rule off. The link editor of the visual builder offers it as a link type, "Web version of the email".

  From this version on, automation emails keep the data they were rendered with in the message history, encrypted, as broadcasts already did, so their web version can be shown. Deleting a contact removes it.

- A broadcast can now send from a sender other than its template's: each variation, in an A/B test too, chooses one of the marketing email integration's senders, or keeps its template's. A transactional email can do the same with `email_options.sender_id`. A sender that is not one of the integration's is refused when saving or sending. A variation whose chosen sender is removed from the integration afterwards is queued for no further recipient until another sender is chosen: the broadcast cannot be scheduled, cannot be resumed while that variation still has recipients to queue, and pauses before its next batch if it is queuing them. The console then offers to change the sender of the paused broadcast. Emails already queued keep the sender they were queued with, and no email falls back to another address.

- `contacts.list` takes `search`, which matches a contact's email, first, last and full name, first and last name together ("Jane Doe"), and external ID.

- The visual email editor has a Library tab beside Structure, with previews of your saved blocks that you can search and filter, and the basic blocks. A block's Insert button adds it at the selected block, where it fits, and the confirmation offers to undo it; you can also drag a saved or basic block onto the email, where a line shows where it lands and a label says why a place does not take it. Saving a block to the library suggests a name from its content, says that templates already using a saved block do not change when it is replaced, and opens the library on the new block. In the editor opened from the Templates page, members who can edit templates can rename a saved block from the library, replace it with the selected block, duplicate it or delete it. The "+" menus of the email's body list every saved block, with a preview, and say why the ones that cannot go there do not fit.

- The console has a new, denser look: the Inter typeface, new colors and tighter spacing.

- The console has a new navigation: a lighter sidebar, which folds to icons and opens over the page when you point at it, or stays open once pinned (Contacts and Broadcasts open with it unpinned, for room), now holds the workspace switcher, the help and the account menus, and the top bar is gone. The sign-in page has a new background photo, by Sean Oulashin.

- The dashboard shows website visits, how rates moved since the previous period, emails sent each day by origin (broadcasts, transactional, automations, other), the latest failures and new contacts, and your upcoming broadcasts. Members who cannot read message history land on the first page they can open. A new workspace's owners get a "Get started" checklist that ticks itself from the provider and senders to the first email, and until then each card says what will fill it rather than showing zeros.

- Settings have a new layout. The side menu groups the pages into Workspace, Sending, Content and Security. General shows the workspace, its languages, email tracking and custom domain in separate panels, with a logo preview. Team & API keys lists members and keys in tables with each one's access, and invitations with when they expire. Each email provider is a card with its roles, webhook status, settings and senders, which you can add from the card. Webhooks are listed with their success rate over the last 7 days and their last success; a webhook opens in a side panel, with its statistics, its secret, a test and a link to its deliveries. Custom fields list the named slots, and how many of each type are still free.

- Templates are listed in a table with a tab per category and a search on name or subject. Each template shows where it is used (newsletters, transactional notifications, automations, lists), and deleting one lists what still uses it first. A Notifuse export or an MJML file is imported from the page header into a new template, and a template's preview has its own link.

- The transactional page shows each notification's open and click rates and its last send, and opens a detail view with sends per day, the latest sends, a preview of its template and the API call in cURL, TypeScript and Python. The message log can be filtered by transactional notification in the console. Each notification's name links to its detail view, a disabled action says why in its menu, and the sends per day can be read as a table by screen readers.

- In web analytics, the attribution rule editor and tester, an explore row's breakdown and a goal's dashboard open full width. The rule tester runs a visit through the rules as you type and can fill it from a pasted link, and the rule editor adds a Quick test of the fields the rule reads, the order of the rules writing the same dimensions and checks on its values and regular expressions; a member without web analytics write permission sees rules read only. A breakdown opens straight on the row's figures, chart and tables, with each value's share and scroll depth, and a goal's dashboard adds its conversion rate, its landing and goal pages, a card for named custom dimensions and buttons to the previous or next goal.

- `compose.yaml` installs Notifuse without a clone, from the image published for its release (`NOTIFUSE_VERSION` in `.env` pins another; from a clone, `--build` builds it), and moves to PostgreSQL 18. An installation made on PostgreSQL 17 is upgraded by its next `docker compose up -d`, after a copy of its 17 data to the `postgres-upgrade-backup` volume, which you delete once satisfied (Self-hosting › Upgrading PostgreSQL says how, and how to roll back). PostgreSQL is now published on 127.0.0.1 only, and every variable of `.env` reaches Notifuse, not only those the file names: check that `.env` holds no stale setting. Notifuse still runs on PostgreSQL 17.

- Liquid follows Shopify Liquid 5.14: `{{ self['first name'] }}` reads a variable by its name, the `squish` filter turns each run of spaces and line breaks into one space, and `first` and `last` give the first and last letter of a text. A `{% for %}` whose `limit` or `offset` is not a number now fails with "invalid integer", so an email that would show it is not sent; before, the loop ignored it. Display conditions decide as before. Notifuse renders Liquid with liquidgo v5.14.2.

### Improvements

- Importing MJML into the visual editor keeps the Liquid written between blocks. An MJML export from Notifuse marks its Liquid blocks and display conditions with Liquid comments, and the import gives them back; in other MJML files, a passage with Liquid between blocks (a `{% for %}` loop around sections, for example) becomes a Liquid block holding that code. `templates.compile` takes `liquid_markers` for these marks.

- The SparkPost and Mailjet integrations are marked deprecated in the console and will be removed in a later version: SparkPost no longer accepts new customers, and Mailjet does not allow sending marketing emails through its API.

- The AI integrations suggest current models: Claude Opus 5.5, Sonnet 5.5 and Haiku 5.5 for Anthropic, Gemini 4 Carbon, Argon and Hydrogen for Google, and GPT-6.1 Sol, GPT-6 Astra and GPT-6.1 Terra for OpenAI. A new integration starts on Claude Sonnet 5.5, Gemini 4 Argon or GPT-6.1 Sol Existing integrations keep the model they name; one saved without a model now uses the new default.

- Emails are rendered with safe-mjml v1.1.0, the new name of the MJML engine Notifuse used (gomjml), and their HTML is the HTML the official MJML 5.4.1 writes: inline `mj-style` applies every selector as MJML does, `mj-html-attributes` is applied, and Liquid tags are kept intact. Moving to MJML 5 changes two things a template can show: the CSS class of `mj-body` is on the `<body>` tag, so a rule aimed at the `div` it was on stops matching, and the `inner-padding` of `mj-hero` applies in every mail client, not only Outlook. A condition written in `mj-raw` tags between sections now applies to the plain-text version too, as it does to the HTML. A template without `mj-body` fails to compile instead of giving an empty email.

- Most dates in the console follow its language: month and weekday names, "3 days ago", the date pickers, the web analytics charts, ranges and annotations, the licence and invitation expiry dates, the day an integration was connected, and the dates in the prompts to restore a blog draft or resume a contact import. Counts and amounts use its separators too ("12 345" in French): contact imports and exports, sending progress, analytics amounts, rate limits and the values in a contact's activity and fields. So do the web analytics counts, percentages and durations ("1,5 k", "12,5 %", "5 min 12 s"). Weeks start on Monday in French, Spanish, German, Catalan and Italian.

- `tasks.get`, `tasks.delete`, `tasks.reset`, `tasks.trigger` and `tasks.execute` (with the internal scheduler off) answer 500 when the database fails, without the internal error in the response, 404 only for a task that does not exist, and 400 for a task ID that is not a UUID. A refusal of a reset or a trigger because of the task's state (not recurring, not failed, already completed) still answers 400, its message now starting with "validation error: ".

- When Notifuse stops normally, during an upgrade for example, an automation step already under way finishes and is recorded before the server exits (for up to 35 seconds, so a webhook step whose endpoint takes its full 30 seconds finishes too), so it does not run again after the restart and its email or webhook is not sent twice.

- The Docker Compose files give Notifuse 75 seconds to stop instead of Docker's default 10, so the work under way (an automation step, emails being sent, web analytics visits) finishes before the container exits. It applies once the container is recreated, for example by `docker compose up -d`. With your own Compose file, `docker run` or Kubernetes, set `stop_grace_period: 75s`, `--stop-timeout 75` or `terminationGracePeriodSeconds: 75` on the Notifuse container.

- `DB_EXPECT_EXISTING=true` makes Notifuse refuse to start instead of creating or initialising its system database, and refuse to create a missing workspace database, on a server that must already hold the data (an upgrade, a restore). Without it, a first start on an empty database is now logged as a warning.

- Upgrading to 44 indexes failed, bounced and complained messages, so the latest ones are found at once on large workspaces. Sending and tracking wait while the indexes build, about a second per 2 million messages when the table fits in memory, longer otherwise, and then while the instance's own links are removed from the click statistics, which takes longer the more clicked links the workspace has recorded.

- `blogPosts.list` answers 400 instead of 500 for an invalid status or a `category_id` that is not a UUID.

- Segments filtering on a clicked link now include a contact as soon as they click it in an email sent from 42.2 on, even when it was not the first link they clicked in that email.

- Opens and clicks on an email whose contact was deleted are no longer recorded. The link still redirects.

- Behind a reverse proxy, clicks on an email's unsubscribe and notification center links are no longer recorded per link, so the contact address these links carry is no longer stored with the click. The public host is read from `X-Forwarded-Host` or `Forwarded`, and links to the instance on another port, or to blog posts on the workspace's custom domain, are not recorded either. Behind a proxy that forwards neither the public host nor one of these headers, links on a custom domain the workspace no longer uses are still recorded. Upgrading to 44 removes from the per-link statistics the links recorded on the API endpoint and on the workspace's current custom domain.

- A tracked link to the instance's own host written with a trailing dot, or to its IPv6 address written another way, now opens directly instead of showing the confirmation page.

- `/api/cron` runs at most 100 tasks per call, or `TASK_SCHEDULER_MAX_TASKS` when it is higher; a larger `max_tasks` is lowered to that limit, and the response gives the number used.

- A broadcast whose last attempt cannot record its outcome is tried again instead of staying in Sending; a run that outlives its time no longer makes the next run send to recipients again.

- With Exit on reply, an email whose journey cannot be checked is retried later instead of being sent, and an email whose journey no longer exists is not sent.

- A reply to an automation email whose subject is only "stop", "unsubscribe", "remove", "remove me" or "opt out" now appears in the contact's activity like any other reply, and ends the journey when the automation has Exit on reply. It changes no list subscription.

- `audience.exclude_unsubscribed` can only be changed before a broadcast starts sending, and a scheduled broadcast that has started sending can no longer change its tracking mode.

- A graceful shutdown ends within 70 seconds, even when closing the database hangs.

- A broadcast run that ends while its recipient feed waits to retry stops at once instead of waiting out the delay.

- A blog category can no longer take a slug whose address another route answers on the blog's domain: `v`, `t`, `r` and any slug starting with `api`, `console` or `notification-center`, where none of its pages would show, and `track`, `unsubscribe`, `health` and the like, where its own page would not while its posts and feed do. An existing category keeps its slug and stays editable; the sitemap lists only its addresses that reach the blog.

- Blocks can now be dragged into empty columns, sections, wrappers, groups and social blocks, wrappers get a drag handle, and a section dragged below nested content finds its place without a sideways move. While dragging, moving the pointer left or right picks the level where the block goes, and the line shows that level. Moving, adding, duplicating or deleting a column keeps the other columns' proportions when their widths are percentages adding up to 100.

- Test emails can now be sent for a mailing list, chosen in the test dialog of a template or a broadcast and preselected with the broadcast's audience list (#423). They then carry that list's working unsubscribe and confirmation links and the List-Unsubscribe header, as a broadcast to the list does; a test for the audience list of a broadcast that also goes to the list's unsubscribed contacts has no header, as the broadcast. Unsubscribing or confirming from such a test, or a bounce or complaint on it, changes the recipient's subscription to the list. `transactional.testTemplate` takes `list_id` and `omit_list_unsubscribe_header`; a test for a list also needs Lists read.

- Groups in email templates now render as in MJML: a group without a width takes its share of the section, a group with a percentage width keeps it, and in Outlook a group sits side by side with the columns and groups of its section, with raw HTML blocks placed between them. A group saved with a width of 100% next to another column or group now makes a row wider than the email in Outlook: give the group and the columns next to it widths that add up to 100%.

- The email editor no longer gives a new group a width of 100%, unless the template's default attributes give groups one, so it takes its share of the section, and the canvas shows each group at the width the email gives it. The Width field of a group shows that share when it is empty. Adding, moving, duplicating or deleting a group in a section resizes the section's columns to the room the groups leave, keeping their proportions.

- A translation's visual editor can import an MJML or JSON file into its language, and export that language's email.

- A temporary database error while updating segment members, or in an automation's "Add to list" or "Remove from list" step, is now retried instead of leaving the contact out of the segment or the list.

- An import of custom events that holds several events of the same name for one contact is no longer refused when an automation runs on every occurrence: each event starts its own journey.

- An automation set to run once per contact no longer starts twice when two events for the same contact arrive at the same time.

- An email event that the provider posts again, after a timeout or an error, is recorded once, so a soft bounce posted again counts once toward marking the contact bounced.

- The soft bounce threshold counts emails: an email the provider tries to deliver several times, as Mailgun reports each attempt, counts once.

- Building a segment takes the same time for each batch of contacts, however far the build has gone, instead of slowing down as it goes (#571). On a workspace with hundreds of thousands of contacts, the daily update of segments with relative dates no longer keeps the database busy for over an hour. Contacts created or deleted during a build no longer make it skip or repeat others.

- `blogPosts.list` returns all posts by the date they are shown with (publication date, or a draft's last edit), newest first, and drafts by their last edit.

- Demo data: the email templates are built from the template gallery's models, and delivery, bounce and complaint events read as Amazon SES notifications, with bounced and complained contacts no longer receiving later emails. Contacts have example.com, example.org or example.net addresses, each broadcast's emails and their timeline entries are dated from that broadcast's own send, and the A/B test shows its sample split between both variations, the winner sent to everyone else, and its recipient counts.

- An A/B test broadcast can be paused or cancelled during its test, while it waits for its winner and while the winner is sent; resumed, it picks up where it was, and the time it spent paused while waiting for its winner does not count toward its test duration.

### Security

- Liquid outputs (`{{ }}`, `echo`, `cycle`) in the HTML of emails are HTML-escaped, so a value of the data, such as a contact field filled in a public form, can no longer add markup or links to an email. Data meant to be HTML, such as a feed that holds an HTML block, needs the new `raw` filter: `{{ global_feed.html | raw }}`; so does a value written into CSS (`mj-style`, a `<style>`) or a script, for data you trust only. Outputs already escaped with `escape` are not escaped twice, also through `newline_to_br`, `strip` or `truncate`; the text of a `capture` is not escaped; the subject and the text version are not escaped. A filter that writes HTML from the data, such as `{{ bio | newline_to_br }}`, now shows its `<br />` as text: write `{{ bio | escape | newline_to_br }}`. In the safe-mjml engine, escaped text placed between components can no longer become a component.

- A template preview, creation or update whose request is larger than 1 MB is refused (413), and the Liquid of one email stops after 10 seconds or a fixed amount of work for all its blocks together, where each block had its own limits.

- A custom domain can no longer be saved on a workspace when another workspace already uses it, whatever its case, port or trailing dot, since that workspace could show its own pages and emails under the other's brand. Notifuse checks that a domain points to it, not who owns it, so the first workspace to save a domain holds it. Workspaces that already share one keep it and can still edit its URL while the host stays the same; one that removes it cannot save it again. A custom domain URL whose domain cannot be read is refused.

### Fixes

- Importing MJML into the visual editor reads the file as MJML does: a bare `&`, a `<` in a Liquid condition, an unclosed `<p>`, an HTML entity such as `&minus;` or an attribute without quotes no longer fail with a syntax error.

- The setup wizard sends telemetry and update checks as it shows them; they were sent switched off unless « Advanced Settings » was opened. It also saves the EHLO hostname it tests with, accepts several root emails as documented, asks for the SSO redirect URI and scopes, accepts a setup where the environment sets only some SMTP or SSO values, and waits for the restarted server before offering to sign in.

- The sender name set in the setup wizard or in System settings is used for system emails; it was always replaced by « Notifuse » unless `SMTP_FROM_NAME` was set.

- Importing contacts from a CSV file no longer counts the newline at the end of the file as a row, nor reports it as a failed contact. Blank lines inside the file are skipped too.

- Undo in the visual email editor no longer drops a change made by the AI assistant or an import: that change is an undo step of its own, where Undo used to go back past it to the email as it was before the last edit made in the editor, and Redo could not bring the change back.

- A `DB_NAME` with capital letters, such as `Notifuse`, no longer stops Notifuse at its second start: the system database is created under that exact name, where it was folded to lower case and then not found.

- An automation started by a custom event no longer starts again when that event is updated, deleted or restored. To start it for a new occurrence, send the event with a new `external_id`.

- A hard bounce, an unsubscribe or a soft bounce that the provider posts again no longer changes a list subscription changed since Notifuse first received it, so a contact whose bounce was cleared, or who subscribed again, stays subscribed.

- Bounces and spam complaints sent by Postmark are applied; their webhook was refused. Auto-replies and the other reports that do not say the address cannot be reached (address change, spam notification, DMARC rejection…) do not count toward marking the contact bounced, and a block by a mailbox provider counts as a soft bounce.

- Liquid's `url_decode` filter keeps a value that holds a lone `%` (as in `50%`) instead of rendering nothing, and `escape` writes quotes as `&quot;`. Notifuse renders Liquid with liquidgo v5.11.3.

- In Liquid, `{{ list[-1] }}` reads the last item of a list, a `{% comment -%}` no longer removes the space after its `{% endcomment %}`, and `{{ list['1'] }}` (an index in quotes) reads nothing, as in Shopify Liquid; `{{ order.items.0.sku }}` still reads the first item.

- In Liquid, a filter is called by its exact name, as in Shopify Liquid: `{{ name | Capitalize }}` now leaves the name as it is (write `capitalize`). `{{ list | join: missing }}` joins the items with nothing, and `{{ text | truncate: 5, missing }}` adds no ellipsis, as in Shopify Liquid. Notifuse renders Liquid with liquidgo v5.11.11, which renders templates faster.

- Opening a Text block in the visual email editor keeps its tables, shown as they are and edited in code mode or a Raw HTML block (Liquid written between table rows, such as a `{% for %}` loop around `<tr>`, is moved out of the table by the browser: write such tables in a Raw HTML block), and the ids, classes and data attributes of its paragraphs and text, the id and title of its links and its empty anchors (`<a name="top"></a>`). HTML pasted from elsewhere loses its classes, ids and data attributes, and its tables become paragraphs.

- Opening a Text block in the visual email editor no longer turns its headings into paragraphs; a heading keeps its level and its own style.

- Opening a text in the visual email editor no longer alters it: styled paragraphs stay apart instead of merging, styled bold or italic text keeps its formatting, images stay, and styles are saved as written (Liquid values and hex colours included). Clearing a text colour removes only the colour, a link inserted with nothing selected appears with its text, the toolbar shows the formatting where the cursor is, and button text held in nested blocks no longer shows twice. Bold, italic and the other styles clicked with nothing selected apply to the text typed next, instead of selecting the whole paragraph, which typing then replaced; they also show and remove bold or italic written as CSS. Button text keeps its images and line breaks, and pasted Liquid is no longer turned into italic or bold. Images keep their srcset, class, border and align, and text written loose in an aligned wrapper keeps the alignment.

- In a blog theme, a post without a publication date no longer shows `<nil>` where its date goes (`{{ post.published_at | date: "%b %d, %Y" }}`), and a whole object written with `{{ }}` lists its fields in the same order at every render. A date written without the `date` filter (`{{ post.published_at }}`) reads `2026-11-15 10:00:00 UTC`, as in Shopify Liquid, instead of `2026-11-15 10:00:00 +0000 UTC`. Notifuse renders Liquid with liquidgo v5.11.8.

- A blog post created through the API without `template_version` opens in the console's editor; it stayed on « Loading template... ». Saving it from the console keeps it on the template's latest version, so the template edits made later through the API still reach the page.

- A Liquid render that reaches its 5-second timeout always fails. In rare cases it could return the text written so far as the email or blog page.

- A blog theme whose Liquid would loop or build without end is refused with an error, within a fraction of a second, instead of running past the 5-second timeout and using the server's CPU after it.

- A Liquid template that would loop or build without end in an email is refused with an error, within a fraction of a second, instead of running until the 5-second timeout and, past its output limit, sending "Liquid error: Memory limits exceeded" as the email's text. Notifuse renders Liquid with liquidgo v5.11.2.

- In the contacts table, Remove from list and Unsubscribe from list on a selection are offered only to members who may write lists as well as contacts, as the server requires and as Add to list already was: a member without lists write had them refused.

- Stopping a CSV contact import, or closing its drawer, stops it: the import went on in the background, and after a closed tab its resume could restart near the start of the file. Each import error is shown on the row it is about; errors were shown on other rows of the batch.

- A bulk unsubscribe from CSV counts the contacts that were not in the list as skipped, not as unsubscribed, and a resumed bulk update keeps the results of its earlier run.

- Importing contacts into lists and the bulk unsubscribe from CSV are offered only to members who may write lists, as the server requires: a member without lists write had every row refused.

- The French console has its apostrophes back: many of its translations had lost them ("Accepter l invitation", "Clé d accès").

- Web analytics durations and counts no longer read "4m 60s", "1h 60m" or "1000.0K" at a rounding boundary, and a small negative value reads "0", not "-0".

- A custom web analytics range starts at midnight in the workspace's timezone on a daylight saving day too, instead of an hour off when the browser is in another timezone.

- The blog theme preview in the console uses pictures bundled with the console, instead of photos of people loaded from Unsplash.

- Negative web analytics amounts, such as refunded goal values, drop their cents from a thousand like positive ones: "-1,235", not "-1,234.57".

- In a contact's activity, a removal from a list reads "Removed from Newsletter" instead of a status change ending in "undefined".

- In a contact's activity and fields and in the message history, the full date shown on hover is the time in the timezone it names (the contact's or the workspace's), in the console's language, not in your browser's.

- `automations.get`, `automations.update`, `automations.delete`, `automations.activate` and `automations.pause` answer 404 instead of 500 for an automation that does not exist.

- Contacts who leave an automation by replying now count in its exited total, past exits included.

- A journey whose saved context is not a JSON object no longer stops the automations of its workspace.

- When saving a journey's last step fails and the journey has a retry left, it ends as that step decided, counted in the automation's completed or exited total, with its end in the contact's activity.

- A journey ended by a reply or by its automation's deletion while one of its steps runs is no longer counted as completed or failed, nor shown as such in the contact's activity.

- With several Notifuse instances, a contact could go through the same automation step twice and receive the same email twice; an instance now claims each journey before it runs it, so another instance leaves it alone. A shutdown hands back the journeys it has not run yet, due at once, and a claim that keeps failing is logged as an error once every 5 minutes.

- In the automation editor, deleting the link out of a branch's path or default path clears that path, which no longer leads to the step it was linked to.

- `broadcasts.get` and `broadcasts.list` give the number of recipients of an A/B test and of its winner (`test_phase_recipient_count`, `winner_phase_recipient_count`) instead of 0, and so do the `test_recipients`, `winner_recipients` and `avg_test_recipients` broadcast analytics measures, while `count_with_ab_test` counts them, for A/B broadcasts sent from 44.0 on.

- In the console, an API key name keeps its hyphens ("website-signup"), as the API accepts them, and the integration drawers are titled with the provider's name, in the console's language: "Add Mailgun integration", not "Add New MAILGUN Integration".

- An API key named with a trailing space, such as "website ", is created as `website@…`, not `website_@…`: the name loses its leading and trailing underscores and hyphens when the key is created.

- An automation's statistics no longer count every journey that entered as in flight; each step shows the journeys actually on it.

- The status filter of outgoing webhook deliveries now filters them. `webhookSubscriptions.deliveries` takes `status`.

- The email provider webhook (`/webhooks/email`) answers 400 for a request it cannot read (a payload its provider's parser refuses, a missing `workspace_id` or `integration_id`) or an integration that is not an email provider, 404 for an unknown workspace or integration, and 500 for a failure on our side, so providers send those events again instead of dropping them. An SES subscription confirmation that AWS does not accept answers 500 too, so SNS sends it again.

- Filtering incoming webhooks by Auth email or User created no longer fails.

- A link to a webhooks tab, filtered or not, opens that tab again, not the messages.

- View more on the failed messages card opens the failed messages.

- A contact's activity (`timeline.list`) no longer shows messages and provider events such as bounces to members and API keys without Message history read, nor website visits to those without Web analytics read.

- Scheduled broadcasts now record when they started sending, as broadcasts sent at once already did. Upgrading to 44 dates the ones already sent from their first email.

- A broadcast paused while its last emails are being queued stays paused, and those emails wait for the resume.

- Scheduling a broadcast fails when its sending task cannot be created, instead of leaving a broadcast that never sends. "Send now" starts that broadcast at once, not another one that is due.

- With Exit on reply, the last email of a journey is sent.

- The test send of a broadcast renders Liquid in its subject and no longer counts in the broadcast's statistics.

- A scheduled blog post now appears on the blog's pages, cached ones included, and at its address only from its publication date.

- The blog's post list in the console now shows every post, not only the first 100.

- On the blog page in the console, a member with Blog write but without Workspace write can now write posts, and a member without Blog write no longer gets buttons that fail: New post, Create Your First Post and Theme are disabled, and the category buttons and the post menus are not shown. Writing or editing a post is disabled, with its reason, for a member without Templates read or write, since a post's content is a template.

- The email builder's AI assistant is in the console's language: its title, its placeholder and its messages were in English whatever the language.

- The subtitle of an integration card in Settings, "Type: …", is translated and names the integration's type in words.

- For a member without Templates read, the message history no longer asks for the template of each message, which the server refused.

- The button that picks the message history's columns has an accessible name, "Select columns", for screen readers.

- The system emails (workspace invitation, sign-in code, circuit breaker alert) now put their text part before their HTML part, as the standard asks, so a mail client that picks the last part it can display shows the HTML.

- The Send Test Email buttons of the templates and broadcasts pages are now enabled for members with Templates read and Transactional write, what sending a test needs, instead of Templates read and Contacts write. The transactional notifications page offers its test only with Templates read too, and the test dialog shows CC and BCC only to members with Contacts read, which they need. The permissions matrix now lists the test email, and the creation and console edit of a transactional notification, under Templates read.

- New notification and Edit are now disabled, with a tooltip naming the missing permission, on the transactional notifications page for members without Templates read: creating offered a template picker they could not load, and saving an edit was refused. Editing a notification managed by an integration stays available with Transactional write alone. Its edit drawer then shows the template's ID, with a note that Templates read is needed to see the template, instead of an empty field, and the page no longer requests templates without Templates read.

- A member without Templates read now sees the template's ID instead of an empty field or "Untitled" in a list's double opt-in template, a broadcast's templates, an automation's email nodes and a segment's email conditions, and these screens no longer request templates such a member cannot read. The template fields carry a lock saying that Templates read is needed.

- After you switch workspace, the console's menu and pages no longer use the previous workspace's permissions until the new ones arrive, nor keep them when the previous workspace answers last.

- `transactional.update`, `transactional.delete` and `templates.delete` now answer 400 with the reason, instead of 500, when they refuse to change the name or channels of a notification managed by an integration, or to delete such a notification or template. `templates.delete` also answers a missing permission with 403 and a revoked API key with 401, as the other endpoints do, instead of 500.

- `transactional.update` clears a notification's description sent as `""`, instead of keeping the old one while answering 200; leaving `description` out, or sending `null`, still keeps it. An API client that always sends `"description": ""` should leave the key out to keep the stored description. Editing a notification in the console no longer erases a `utm_term` set through the API: the form shows it beside the other UTM parameters.

- Liquid in templates now matches Shopify Liquid in more cases: `{% if order.total == 100 %}` matches numbers from your data, accented text is no longer corrupted by `capitalize` or `truncate`, amounts are exact (`0.1 | plus: 0.2` is `0.3`), `date` supports `%-d` and formats timestamps, and conditions on a text containing "and" or "or", tags written over several lines and `{%- raw -%}` work.

- The blog's sitemap now lists the blog's posts, with the date of their last change, and the page and feed of each of its categories, on the custom domain in lower case. robots.txt names the sitemap by its absolute address, as search engines require, and both answer 405 to a method other than GET or HEAD.

- A blog feed read with both `If-None-Match` and `If-Modified-Since` is sent again when it changed, instead of answering 304 because of the date; `If-None-Match` also matches a list of ETags and `*`. A feed's `Last-Modified` moves when a scheduled post goes live, so a reader that only sends the date sees the post.

- `{% if tags contains "vip" %}` on a list now matches only the element `vip`, no longer `vip_gold`. Check templates that relied on the partial match.

- As in Shopify Liquid, `{{ item.size }}` on an object without a `size` field now gives its number of fields: use `item["size"]` to test an optional field. A filter given too many arguments now shows nothing instead of the unfiltered text.

- As in Shopify Liquid 5.11, `{% snippet %}` and `{% render variable %}` are no longer supported: a template or blog theme using them shows a Liquid error. Use `{% render 'name' %}`.

- In the email editor, saving a block now always starts as a new saved block, and "Replace an existing block" only lists saved blocks of the same type. Before, the dialog could open on updating another saved block that merely looked alike. The confirmation now appears once the block is saved, and the dialog stays open if saving fails.

- In the email editor, the canvas now fits the space left for it. It was taller, which made the bottom of a long email hard to reach.

- In the email editor's structure tree, a block dragged down now lands where the line shows, and the line only appears where the block can go.

- The file manager now lists up to 10,000 files of the bucket instead of the first 1,000, says when there are more, and shows folders created outside Notifuse.

- Deleting a folder in the file manager now deletes its files too.

- Emails sent in a template's translation now leave from the sender chosen on the template, with its reply-to, instead of the email integration's default sender with no reply-to. Emails already queued before the upgrade keep the sender and reply-to they were queued with.

- A transactional email sent with `email_options.reply_to`, or relayed through the SMTP bridge with a `Reply-To` header, now uses that address even when its template has a reply-to of its own.

- Test emails sent to an address typed with capital letters are now recorded under the contact's address, so they show in the contact's history and are erased with the contact.

- In templates written in the MJML editor, an attribute value containing an escaped double quote or angle bracket, such as `alt="27&quot; monitor"` on an image, no longer fails the compile, and a quote escaped in the HTML of a text or raw block now reaches the email intact.

- `broadcasts.get` with `with_templates=true` now returns the latest version of each variation's template, the one that is sent, instead of its first version.

- The `count_transactional_messages` measure of message history counts only the messages sent by a transactional notification. It counted every message outside a broadcast, automation emails, template tests and double opt-in confirmations included.

- An analytics query can be ordered by any of its schema's measures, selected or not. A time series with a date range stays in period order as long as its periods are filled (see the next line). Ordering by a measure whose SQL is a column or `*` rather than an aggregate failed before.

- An analytics time series split by a dimension keeps every value of each period: the periods filled because they had no data get a row for each value, and two values of the same period no longer overwrite each other. In a filled period, a `max`, `min` or `avg` measure is empty instead of 0. A series that would fill more than 50,000 rows, split by a dimension or not, is returned without the filled periods, in the order the query asks for, if it asks for one.

- `templates.compile` with an empty `mjml_source` and a visual tree renders the Liquid of the tree's `mj-liquid` blocks, and applies the preview text override to a tree without an `mj-preview` block; it left the first as raw Liquid and dropped the second.

- `timeline.list` answers an empty list instead of `null` for a contact without entries.

- The audit log names the theme version a `blogThemes.create` saved, also when the theme's files are large.

- Segments with relative dates, such as "opened in the last 7 days", now drop the contacts that no longer match at their daily update, and a segment updated to match nobody is emptied. The first daily update after the upgrade removes the contacts that stopped matching earlier, so automations and webhooks on leaving a segment receive those exits at once.

- The upgrade to 44.0 removes the segment memberships left behind by deleted contacts, mostly by deletions before 38.0, without any segment exit in the timeline, webhooks or automations, so segment counts and member lists no longer include them.

- A broadcast or automation email being sent when Notifuse stops normally is waited for up to 40 seconds after the stop begins, instead of 10, so one that ends within that time, as every send through an HTTP provider (Postmark, Mailgun, Mailjet, SparkPost, SendGrid) does, is no longer sent again after the restart. An SMTP or SES send now gives up after 100 seconds and is retried: it had no limit, and one over 2 minutes was already sent again. A send that times out is retried, never failed for good as a refused recipient. A transactional, test, double opt-in or SMTP bridge email sent through an SMTP integration now also ends with its request: when the caller disconnects, or after the SMTP bridge's 30 seconds, the SMTP exchange is closed.

- When Notifuse stops normally, a broadcast being sent records the batch it has just queued before its task is handed back, and one started by "Send now", a winner selection, a resume, `/api/cron` or `tasks.execute` is stopped and waited for: no batch of it is sent twice after the restart.

- A blog's canonical URL set in Settings › Blog, or a category's, no longer reaches every page under it. Themes received them as fallbacks, so the default theme told search engines that each post was a copy of the category page or of that one address; each page now keeps its own canonical, else its own address. Settings › Blog no longer has a blog-wide canonical field.

- Adding a third variant to an automation's A/B test step no longer makes the editor redraw without end.

- In the email editor, a unitless line height such as 1.5 is shown as it is instead of "2 %", and an image without a width fills its column as it does once sent.

- Cancelled broadcasts are no longer listed under Failed, and a data feed no longer says its URL is required as soon as it is switched on.

- The links of a template preview (unsubscribe, preferences, notification center) are built for the test data's contact instead of john.doe@example.com.

- Pressing Escape while editing a contact's field cancels the edit instead of closing the contact. An email previewed from a contact's timeline shows its personalisation: `timeline.list` returns message data decrypted, as `messages.list` does.

- A web analytics goal's dashboard shows the period's median, as its card does, instead of an average of daily medians. Filtering from page 2 of an expanded table no longer leaves an empty page, attribution rule errors clear once fixed, and a cancelled backfill is no longer shown as failed.

- A web analytics attribution rule without conditions, such as the seeded Default Channel, can be edited and saved in the console, where it always matches as the server allows. The editor required at least one condition.

- In Web Analytics Explore, a minimum of 1 session per row now stays applied instead of reverting to 10, including when the AI assistant sets it.

- Blog themes made from the default theme keep the space in "Mar 14, 2024 · 8 min read" and no longer cut post text on phones; existing themes keep their own CSS.

- Settings › Webhooks no longer reports a failed save when Save is pressed with fields missing, renaming a custom field label can no longer move it to another field, and new API keys get an address without the API endpoint's port.

- A scheduled broadcast with an A/B test now sends its test sample first and waits for its winner, as one sent right away does, instead of sending every variation to the whole audience. A scheduled broadcast shows as sending once it starts, and can be paused. Scheduled A/B broadcasts sent this way before the upgrade, which stayed scheduled, show as sent.

- Creating a list under an ID that another list already uses, or that a deleted list used, now says so instead of failing with « Failed to create list ». The console checks the ID while you type and shows the refusal on the ID field; through the API, `lists.create` answers 400 with the code `list_id_exists` or `list_id_deleted`. A deleted list's ID cannot be reused.

- A segment or automation filter reading a value inside a custom JSON field as a date, with « greater than » or « less than », was refused when counted or saved. Such a value now offers before, after and equal to, with a date picker, and in or not in the last N days, automation entry conditions included.

- A filter on a text value inside a custom JSON field now matches it: « equals » never matched and « not equals » matched every contact, a date in an automation entry condition never matched, and a number stored as text made a segment fail. Segments whose stored query changes are rebuilt after the upgrade, so contacts join or leave them, with their segment events, which can start automations; a filter written with the quotes typed in (`"gold"`) stops matching. An automation entry condition on an event property or a timeline change no longer blocks the contact's write when a value looks like a date or a number and is not one, such as 2026-02-30. A segment that meets a value it cannot convert says which contact holds which value, in its count and in the contacts view, instead of failing without a word.

- A contact holding a custom JSON value that cannot be converted no longer stops its memberships from updating in every other segment, nor fails automation branch and filter steps, which now treat it as a missing value; there, as in entry conditions, a date must be written as ISO 8601 (2026-01-05).

- A segment or automation entry condition created through the API with a single condition at its root, without a group around it, opens in the console's editor instead of « A branch condition is required... ».

- The segment form no longer drops unsaved changes when closed (it asks first), no longer sends a condition still being written, says why it cannot be saved instead of doing nothing when there is no condition, and refuses a name that gives no ID (one without a Latin letter or digit), which the server rejected. A failed save stays in the form with its reason.

## [43.0] - 2026-11-07

- **Feature**: Contacts can now agree to or refuse open tracking and click tracking, each on its own. Their choice is stored on the contact (`tracking_opens_consent`, `tracking_clicks_consent`, with the date and source of the change), set through the API, the console, CSV import and the notification center, exported, filterable in the contact list and in segments, usable as an automation trigger field, and sent in contact webhooks. A contact who refused gets no open pixel or no tracked links, and a later refusal also stops recording opens and clicks of emails already sent.

- **Feature**: Workspace settings now turn open tracking and click tracking on separately, and choose what happens for contacts whose choice is not recorded: track them (the default, as before) or not. Some regulators, such as the Italian Garante and the French CNIL, expect tracking to require consent; **if that applies to you, set "Contacts without recorded consent" to "Do not track"**.

- **Feature**: The notification center says on one line whether email performance tracking is on for the contact, with a dialog where they make that choice. Templates can link to that dialog with `{{ tracking_preferences_url }}`, or offer a one-click refusal with `{{ tracking_optout_url }}`, which asks the contact to confirm before recording anything.

- **Feature**: A broadcast can be sent without open and click tracking, keeping its UTM parameters. Transactional notifications get the same option (`tracking_mode: no_tracking`), next to `disabled`, which also leaves out UTM parameters.

- **Improvement**: Open and click rates, in broadcast statistics, A/B test results, the analytics dashboard and per-link click rates, are now counted over the emails that were tracked, and their tooltip says how many when some were not. The automatic A/B winner is chosen the same way; when no variation has a tracked email for its metric, you pick the winner, and the console now offers that choice on every completed test, including those set to choose their winner automatically. Emails sent before the upgrade count as tracked, so their rates do not change.

  Contact webhook payloads gain the four tracking consent fields; make sure a receiver that validates payloads accepts them.

- **Improvement**: From this version on, automations carry contacts through more than ten steps in a row without a delay, and a journey interrupted between two steps, by a restart for instance, picks up again at the next step.

- **Improvement**: When an email provider answers that emails arrive too fast, the email integration now slows down, then climbs back to its rate limit once emails go through. The refused email is sent again at the slower pace and keeps its attempts, and its broadcast keeps sending. A quota named in the refusal, or refusals that continue for 30 seconds at a tenth of the rate limit, pause the integration's broadcasts.

- **Improvement**: A broadcast that also goes to the list's unsubscribed contacts ("Exclude unsubscribed recipients" switched off), for a security, outage or legal notice, no longer carries the List-Unsubscribe header, so mail clients show no Unsubscribe button on it. Draft and scheduled broadcasts are sent this way too; emails already queued before the upgrade, for a broadcast that is paused or still sending, keep the header. The unsubscribe link in your template is unchanged.

  **Before you upgrade, check that this switch is on for your regular campaigns**, including those created through the API without `exclude_unsubscribed` before 42.0, which were saved with it off.

- **Fix**: Links whose URL holds a `%` that starts no escape, such as `https://shop.com/50%off`, now get the UTM parameters and the web analytics identity token like any other link, and their clicks count in the per-link click statistics and segment link filters. These links already redirected and counted in the email's click total.

- **Fix**: In emails sent from this version on, a link written with a space after its URL no longer gets its UTM parameters after the space, which sent the recipient to a different page, often a missing one. Links with a leading space or a line break inside now get their UTM parameters and identity token, and clicks on such links count per link, in emails already sent too. A `mailto:` or `tel:` link written with a leading space is no longer wrapped in a tracking redirect.

- **Security**: The build tooling of the console, the notification center and the web analytics SDK now uses `minimatch` 11, which fixes a denial of service through crafted glob patterns ([GHSA-g3hv-75wg-m249](https://github.com/advisories/GHSA-g3hv-75wg-m249)). Neither runs in the shipped app. The console also moves to Lingui 6, whose translation tooling no longer uses a `glob` version that keeps reading the disk after its time limit ([GHSA-3g3m-2fjr-6pw4](https://github.com/advisories/GHSA-3g3m-2fjr-6pw4)); building the console now needs Node.js 22.19 or later.

## [42.2] - 2026-11-05

- **Improvement**: Tracked links now ask the visitor to confirm before opening another site whenever Notifuse cannot verify that the email itself contained the link. Links in emails sent from now on carry that proof and redirect directly as before. Links in emails sent before the upgrade that lead to another site, legacy `/visit` links and links clicked from a template preview show a confirmation page naming the destination. Unsubscribe and notification center links keep working directly.

  **Upgrade while no broadcast is paused or still sending if you can:** emails queued before the upgrade go out with unsigned links, so their links to other sites show the confirmation page.

- **Improvement**: A workspace whose creation stopped partway can now be created again under the same ID, and a leftover database that already holds tables is refused with a message naming it. A workspace deleted while in use no longer gets its database back. Updates at startup no longer stop on a workspace whose database has no tables, which is now set up shortly after startup. An update that cannot start because a workspace's database is missing says how to fix it, and instances starting together now apply updates one at a time.

- **Fix**: Without a licence covering granular permissions, an owner can now put a member or an API key back on full access from the permission editor; only a narrower set needs the licence, as for invitations and new API keys. The permission editor, the invitation form and the API key form now grey out only the choices that would narrow access and keep "Grant all" available.

- **Improvement**: The members list now shows Full Access for every member and API key with full access, including one that can also read audit logs, and No Access for one whose permissions were all revoked. The count shown for other members only includes permissions that grant access.

- **Security**: Requests naming a workspace that does not exist no longer open database connections or close other workspaces' idle ones.

## [42.1] - 2026-10-28

- **Security**: Single sign-on now uses `go-jose` 4.1.6, which fixes a denial of service where a crafted RSA key in the signing keys published by the identity provider could use excessive CPU ([GHSA-mgcc-cww5-fp2q](https://github.com/advisories/GHSA-mgcc-cww5-fp2q)).

- **Fix**: `gomjml` now comes from the Notifuse fork, which carries [gomjml PR#59](https://github.com/preslavrachev/gomjml/pull/59) until it is released upstream: a font declared in an email template with `mj-font` under the name of a font Notifuse otherwise loads from Google Fonts (Lato, Open Sans, Roboto, Ubuntu or Montserrat) now replaces Google's stylesheet instead of being loaded alongside it, so emails use your own font files.

- **Improvement**: The SMTP settings of the setup wizard and system settings now require a password when a username is entered, and a username when a password is entered, before testing or saving the connection. Leave both empty for a server that needs no login.

## [42.0] - 2026-10-23

- **Security**: Webhook subscriptions and automation webhook nodes now refuse private, loopback, link-local and reserved addresses, when the URL is saved and when it is called.

  **If your webhooks reach a service on your own network — n8n or another container on the same Docker network, an internal API — set `WEBHOOK_DELIVERY_ALLOW_PRIVATE_HOSTS=true` before you upgrade.** Until it is set, those webhooks stop delivering, and a contact that reaches such a webhook node fails that journey after its retries.

- **Security**: Email provider webhooks now only act on emails Notifuse sent to the address each event names. Other events are ignored and no longer listed in the Email Provider Webhooks logs, and soft bounces already recorded count towards the bounce threshold on the same terms. **If a relay of yours posts events for an SMTP integration to `/webhooks/email`, set each event's `message_id` to the email's `X-Message-ID` header and its `recipient` to the address the email was sent to.**

- **Security**: The email editor now displays template content without running its scripts, email and blog theme previews run in a sandbox, and a contact's page views only open pages of the workspace website or of a domain listed in web analytics settings.

- **Security**: Email provider event webhooks (`/webhooks/email`) and the Supabase hooks now refuse bodies over 10 MiB and 1 MiB, far above what providers send, or that take more than 30 seconds to arrive, and the server now closes connections that take more than 20 seconds to send their headers or stay idle for 70 minutes. Each event of a SendGrid, SparkPost or Mailjet batch now keeps only its own payload in the webhook event log.

- **Security**: Workspace databases are now only created for existing workspaces, under a name that is always checked and quoted.

- **Security**: `SECRET_KEY` can now list several keys separated by commas, to replace it: the first key encrypts and signs, and when Notifuse starts it re-encrypts with that key the stored data the other keys open. Notifuse no longer starts when that first key is the `SECRET_KEY` value `compose.yaml` used to provide by default, the `env.example` placeholder or shorter than 32 bytes, or when `SECRET_KEY` cannot open the stored data (none of the stored workspaces or, before the first workspace, none of the encrypted system settings; or a stored setting that single sign-on or the SMTP bridge needs), and `compose.yaml` now requires `SECRET_KEY`. Tokens are also checked against the kind of account they were issued for, the system settings answer only a session that is still signed in, and an invitation link only opens the workspace and address it was sent for, until it expires. The address of an API key can no longer be invited, and API responses no longer include a workspace's encrypted secret key.

  **If your `SECRET_KEY` is one of those values or shorter than 32 bytes, including when a tool such as Coolify copied the `compose.yaml` default into your settings: in the same step as the upgrade, generate a key with `openssl rand -base64 32` and set `SECRET_KEY=<new key>,<current key>`, writing twice any comma your current key contains.** An earlier version would read the list as a single key. Stop every instance, then start them all on 42.0 with it; once they all run, set the new key alone, without quotes or spaces around it. If you never set `SECRET_KEY`, your current key is the former default, which the installation guide gives. Setting the new key without your current key after it would leave your stored data unreadable. Everyone then signs in again, API keys must be deleted and created again, pending invitations must be sent again, and scripts that call `user.rootSignin` or `demo.reset` sign with the new key.

  **If your `SECRET_KEY` contains a comma, write each of its commas twice in the same step as the upgrade**: Notifuse now reads a single comma as a separator between keys.

- **Fix**: Audit log entries for workspace actions now carry the actor's name, and actions taken with an API key are recorded with the `api_key` actor type. Entries recorded before the upgrade are unchanged.

- **Improvement**: In the email editor, a raw HTML block now shows the fonts imported in the template, and all of its content when its column changes width.

- **Improvement**: An invitation link that was already accepted, cancelled or has expired now says the invitation is no longer valid, instead of failing with an error or signing out the person who opened it.

- **Improvement**: Web analytics goals tracked with numbers or booleans in `properties`, or a numeric string `value` such as `'49.90'`, are now recorded along with the rest of the visit. `trackGoal` converts these before sending, and skips, with a console warning, a goal it can't convert or that exceeds a limit.

- **Security**: On a UTF-8 database, web analytics no longer drops the visits it receives alongside a visit holding text, a goal value or a session id the database can't store. Such a visit is now kept, less any page view or goal that can't be stored, with its other details in a form the database accepts.

- **Fix**: On PostgreSQL servers that report errors in a language other than English, web analytics now creates a missing monthly partition, as it already did on English ones, instead of dropping the visits dated in that month along with the other visits written with them.

- **Improvement**: The blog API (categories, posts and themes) is now in the API reference. `blogPosts.list` pages with `page` and `limit` (not `offset`), and a missing blog permission answers 403.

- **Fix**: An email's `List-Unsubscribe` link opened in a browser now leads to the notification center, which asks the contact to confirm (#450). One-click unsubscribe also accepts `multipart/form-data`.

- **Improvement**: A Custom Endpoint URL saved with a trailing slash no longer adds `//` to tracking, unsubscribe and notification center links.

- **Improvement**: Links whose URL contains an apostrophe or a double quote, such as `…/blog/what's-new` or a link personalised with a name like O'Brien, now take recipients where they point, with or without click tracking, as do links that encode a character, such as the `&#038;` WordPress writes for `&`. A code-mode link whose URL holds `&quot;` or `&#X27;` no longer fails to compile.

- **Fix**: Unsubscribing from an automation email now works for contacts who aren't on the automation's list, and for emails sent before the contact or its list was deleted.

- **Fix**: Unsubscribes reported by Mailjet are now recorded as unsubscribes instead of spam complaints: the email counts as unsubscribed rather than complained, and `email.unsubscribed` is sent instead of `email.complained`. When the email was sent for a list, the contact is also unsubscribed from that list by the rules of its unsubscribe link (for an automation email queued before this version, the automation's current list). The webhook event log, the contact timeline and the integration's webhook status show these events as unsubscribes, with no need to register the webhooks again; unsubscribes reported before the upgrade stay complaints.

- **Improvement**: A list can no longer be deleted while a live automation uses it for its emails, adds contacts to it or is triggered by it. `lists.delete` then answers `409` naming those automations (a member or API key that can't see automations is only told how many): pause them first. An automation that uses a deleted or missing list in one of these ways can't be activated, and a live one can't be saved while it still does. If saving a live automation fails and its previous version can't be put back live, the automation is now paused when it can be, and the error says what state it was left in.

- **Fix**: Spam complaints on automation emails, and hard bounces from contacts who were never on the automation's list, are now recorded on that list, so the list's broadcasts and the marketing and blog emails of its automations no longer reach that address. This covers automation emails queued from this version on, which carry their list in the message log and in `email.*` webhook events. A `list.complained` or `list.bounced` event is recorded too, unless the contact was removed from the list. Contacts who were never on it now appear there as `complained` or `bounced`, and match its "in list" segment conditions that don't filter on status.

- **Improvement**: Spam complaints and hard bounces are less likely to be lost, or to make part of an import fail, when they arrive while the same contacts are being imported or subscribed. The conditions of automations triggered by `email.complained` or `email.bounced` now see the list status the complaint or bounce set.

- **Improvement**: A contact removed from a list now stays removed when they unsubscribe, and changes to their status no longer trigger `list.*` events. A hard bounce now also marks the lists a contact was removed from, so they can't be added back to them, as when the bounce came before the removal. Subscribing a removed contact again after an unsubscribe, from the subscribe form, the notification center or `lists.subscribe`, now asks for double opt-in, as for a contact on the list, and the subscribe form no longer sends a confirmation email to a removed contact who bounced or complained.

- **Fix**: Broadcasts created through the API without `exclude_unsubscribed` now leave out unsubscribed contacts, as in the console. Bounced and complained contacts are always left out, and unsubscribing keeps an existing bounce or complaint. Broadcasts created before the upgrade keep their saved setting.

- **Security**: Contacts can no longer join a private list from the notification center: they can only leave the private lists they are on. The page no longer shows private lists they left or were removed from, nor a public list they were removed from as one they are on. Integrations that used `/subscribe` with an `email_hmac` to add contacts to private lists must use `lists.subscribe` instead.

- **Fix**: Liquid typed in the visual editor is now kept as typed (#438), and templates saved with curled quotes, `≠` or `&gt;` in their Liquid are repaired when they render. A comparison that now runs may show Liquid's type error, such as a number compared with a quoted value (`> "100"`): remove the quotes.

- **Improvement**: In the visual editor, block attributes, such as an image's alt or title text, can now contain `"` and `<`.

- **Security**: Liquid inside contact data, data-feed values or API-provided data is now rendered as plain text when a visual-editor email is compiled. A single render's output is capped at 10 MB.

- **Fix**: Resending a workspace invitation now sends a working link (#436). Inviting an address again refreshes its pending invitation instead of adding a second one, and accepting finds the invitee's existing account whatever the letter case.

- **Improvement**: Invited users can sign in with SSO before opening their invitation (#436). Their first SSO sign-in creates the account, even in invited-only mode or outside `OIDC_ALLOWED_DOMAINS`, and the workspace list shows their pending invitations with a **Join** button. This needs an identity provider that vouches for the address (`email_verified`; from Google, only for a Gmail or Workspace address; from Microsoft Entra ID, `xms_edov` for a member of your tenant); otherwise SSO creates no account for an invited address, even with `OIDC_AUTO_CREATE_USERS`, and the invitee uses the emailed link. A sign-in refused by the domain allowlist now says so.

- **Improvement**: Signed-in users other than the root user who belong to no workspace now see the workspace list instead of the workspace creation form.

- **Improvement**: The notification center now saves a contact's browser language and timezone on their first interaction rather than on page load, so email security scanners that only open the page no longer change them.

- **Security**: Dependency updates clear the open Dependabot and `npm audit` advisories that have a fix, including `dompurify` 3.4.17 and `seroval` 1.6.9 in the console, and `vite` 7.3.7 and 8.3.3 for advisories in its development server. `braces` and `katex` stay open until a usable fixed version exists.

- **Security**: The server is now built with Go 1.26.10, which fixes vulnerabilities in its HTTP/1 and HTTP/2 handling, MIME parsing, TLS, certificate verification and HTML templates. Building from source now requires Go 1.26.10 or later; if a Docker build stops with “go.mod requires go >= 1.26.10”, run it again with `--pull` (for example `docker compose build --pull`).

- **Improvement**: Signing in after moving an instance to a new domain now explains the fix: set `API_ENDPOINT` to the new address and restart (#435). The self-hosting docs gain a "Changing your domain" page.

- **Improvement**: `CORS_ALLOW_ORIGIN` now accepts a comma-separated list of origins, as documented.

- **Improvement**: `templates.update` on a deleted template now answers `404` and leaves it deleted (#442).

- **Improvement**: Creating a template with the ID of a deleted template now says why it is refused, and `templates.get` returns `deleted_at`. The template editor says that the editor mode can't be changed after creation (#442).

- **Improvement**: "Detect from website URL" now only picks a logo that loads as an image (#432).

- **Fix**: A contact removed from a list is now treated as off the list everywhere: broadcasts, segments, automation conditions and nodes, the API's `contact_lists` and a template's `contact.contact_lists`. Upgrading updates existing segments and live automations, and affected contacts get one `segment.left` or `segment.joined` event per segment.

- **Improvement**: Adding a removed contact back to a list with the status they had now records `list.subscribed` (or `list.pending` while awaiting double opt-in) on their timeline and as a webhook event, so "every time" automations triggered by it enroll them again, imports included. A re-add that moves them to awaiting double opt-in now sends `list.pending` as a webhook event too. Removing a contact who is already removed records nothing.

- **Improvement**: Webhooks now receive `list.pending` when a contact who unsubscribed from a list subscribes again and has to confirm, as their timeline already showed. Until now, webhooks heard of them again only when they confirmed. A status change to pending from the console, the API or an automation's Add to List node sends it too, with the status the contact came from in `previous_status`.

- **Fix**: A broadcast filtered by several segments now sends one email to a contact who belongs to more than one of them, where it could send one per segment. Such a contact also counted as several recipients in the broadcast's totals and in its A/B test.

- **Improvement**: Broadcasts to large lists are faster to send. Fetching each batch of recipients no longer rereads the part of the list already sent.

- **Fix**: When an A/B test's winner is picked by hand, the rest of the list now receives only the winning variation.

- **Improvement**: A broadcast now reaches each contact once when its A/B winner is picked through the API during the test phase, or when it is paused and resumed while a batch is being prepared.

- **Improvement**: A broadcast whose sending keeps failing is now marked failed once its last retry has failed, instead of one attempt early while that retry went on to send to the rest of the list. A pause made during that last attempt is kept.

- **Improvement**: Telemetry, when switched on, now also reports whether a workspace uses SendGrid.

- **Improvement**: Broadcasts and automation emails now go out at the rate limit set on their email integration. Each email integration sends up to 10 emails at once (1 over SMTP), where a workspace sent one at a time and never more than 3,000 per minute, and the queue is fetched without sorting its whole backlog each time. Keep the limit at or below what your provider accepts, minus your transactional traffic. `EMAIL_QUEUE_CONCURRENCY` and `EMAIL_QUEUE_SMTP_CONCURRENCY` set the number of simultaneous sends.

- **Improvement**: Restarting Notifuse during a broadcast now lets the emails being sent finish instead of sending them again after the restart. When a provider failure pauses broadcasts, the emails being sent at that moment are paused with the rest, and the integration's other queued emails, such as automation emails, go out again after the cooldown, starting with a single test email. An integration with a low rate limit no longer holds up the sends of other workspaces.

- **Improvement**: With several Notifuse instances on the same database, an email that one instance has just failed or given up on is no longer sent again straight away by another.

- **Improvement**: Template names can now be up to 255 characters (#463), and an accented letter in a template or workspace name counts as one character. The console shows the limit of the name and ID fields of templates, transactional notifications and workspaces as you type, and an ID filled in from a long name now fits its limit. The API now refuses with the reason (400) a transactional notification whose ID is over 32 characters or whose name is over 255, and a new workspace whose ID is over 20 characters or has uppercase letters.

- **Change**: The database schema moves to v42. Workspace databases get updated `contact_lists` and `message_history` trigger functions, and their stored segment queries and live automation triggers are updated in place; segments are re-evaluated for contacts removed from their lists. The system database is untouched.

## [41.0] - 2026-09-17

- **Feature**: Audit logs. Logs → Audit logs shows who did what in a workspace — a member invited, a permission set changed, an API key created, an integration edited, a template saved, a broadcast scheduled, a contact deleted — with the address it came from, the request it belonged to, and whether it succeeded, failed or was refused. The security-sensitive entries carry a before/after of what changed, with every password, secret and key replaced by `[redacted]`; the fact that they changed is kept, the values are not. Failures are recorded too: a sign-in for an unknown address, a wrong or expired code, a request refused by a permission check or by the licence, each with the reason the response deliberately does not give away. What is never recorded is the data plane — contact upserts, sends, tracking, custom events — which belongs in Logs, not in a trail.

  Entries live in the system database, keyed by workspace, so deleting a workspace deletes nothing from the log: the record of who deleted it, and of what they did before, survives. The table is append-only — a database trigger refuses every UPDATE and TRUNCATE, and every DELETE except the retention purge — so no code path in Notifuse, and no stray statement through its database role, rewrites history. It does not stop the owner of the database, who can disable the trigger, and the docs say so rather than pretending otherwise. A root user can switch the tab to the whole deployment: every workspace plus the deployment-level entries — sign-ins, the licence, the system settings.

  Reading the log is an opt-in grant. Owners always see it; a member or an API key sees it only when given the new Audit logs read permission, which is deliberately not part of "full access" — full access should not imply reading every colleague's email address, IP address and refused actions, and adding it to full access would have turned every existing full-access member into a restricted one on upgrade. The tab filters by date, action, outcome, actor, target and IP, pages by cursor, and exports the current filter as CSV or NDJSON (up to 100 000 rows; the export is itself recorded). Retention defaults to 365 days; an owner sets the workspace's own in Settings → Audit logs (0 keeps forever, otherwise 30 to 3650 days) and a root user sets the deployment default in the system settings. Each purge that removed something is recorded. Also available as `auditLogs.list`, `auditLogs.get`, `auditLogs.actions`, `auditLogs.export` and `workspaces.setAuditLogSettings`.

- **Change**: Audit logs are the sixth Licensed Feature, in the Enterprise tier. The gate is on **recording** and on nothing else: without a key covering `audit_logs` nothing is written, and nothing is refused — the page, the export and the retention setting stay available and show whatever was recorded while a key covered it. A key that lapses past its 30-day grace stops recording and writes one marker entry, `licence.recordingStopped`, so the gap is never silent; installing a key writes `licence.recordingResumed`. The startup log says `audit_logs_recording=false` when this applies. Enterprise keys issued since v40 already carry `audit_logs`, so nothing has to be re-issued. The LICENSE file of v41 and later names the sixth capability; v40 and earlier are unchanged, as the licence promises. The retention purge never consults the licence: deleting data must not depend on it.

- **Improvement**: Every API response now carries an `X-Request-ID` header, generated when the client sent none and echoed when it did. It is stored on every audit entry, so an entry can be tied back to the application log line that served it.

- **Change**: The database schema moves to v41: an `audit_logs` table in the system database, with its append-only guard and retention functions. Workspace databases are untouched.

- **Improvement**: The AI email designer now knows which category a template belongs to and designs for it. A marketing template gets a footer carrying a visible unsubscribe link and a link to the notification centre, and the assistant keeps that footer when it rebuilds the layout; a transactional template gets neither, since an API send has no list to unsubscribe from; a double opt-in template gets its confirmation button. Its list of Liquid variables now says which ones are available for which kind of send, so it stops using a variable where the send would render it empty.

- **Fix**: The AI assistants no longer stop halfway through the job. The email designer would set the subject, leave the template empty, and only build it once you asked whether it had finished; the blog assistant could do the same with an article. It gets one response per message and never sees the result of a tool call, but nothing told it so, so it would set the subject, wait for a turn that never came, and leave the template empty until you asked whether it had finished. Both are now told to make every change in one response, to build the email or the article before writing the subject or the title so a long answer loses the commentary rather than the work, and to write the reply as ordinary text. That last point cannot be obeyed by Gemini, whose function-calling contract puts the answer after the tool results rather than alongside them, so a Gemini turn left a correctly built email under a collapsed Thinking block with no reply anywhere. When a response carries tool calls and no text, the assistants now send the results back for one more round purely so the model can write that reply; a model that already answered never triggers it and nothing extra is billed. An email or article that arrives incomplete, which is what a response cut off by the token limit looks like, now says so in the thread instead of failing silently.

- **Security**: Cleared the eleven open Dependabot alerts. `google.golang.org/grpc` moves to 1.83.2 in both Go modules, closing a crash in gRPC's xDS server on a request with no `:authority` or `Host` header; Notifuse runs no xDS server, but the module version is what a scanner matches on. The three front-ends move to `vitest` 4.1.11, because the arbitrary-file-read fix in `@vitest/mocker` has no 3.x release, and to `js-yaml` 4.3.2; both are build-time only, and `npm audit` is clean in all three.

## [40.0] - 2026-09-04

- **Licence**: Notifuse v40.0 and every later release are published under the **Business Source License 1.1**, and each one converts to **AGPL-3.0-or-later four years after it ships**. Every version up to and including v39.x stays AGPL-3.0-or-later permanently; the change is not retroactive and cannot be made so.

  What you may do is close to what you could do before, and the Additional Use Grant says it in full rather than leaving it to interpretation. You may run Notifuse in production, for a business, at any scale. You may read, modify and redistribute the source. You may host it for other people **and charge them for it** — the grant permits third-party hosting explicitly, which is the clause most licences of this kind exist to forbid. The one thing it withholds is using a Licensed Feature in production without a key, and the five are named in the licence file itself rather than on a web page we could quietly edit: a fourth workspace, a permission set that is not full access, an Amazon SES tenant, single sign-on, and a multilingual template variant.

  The reason is maintenance, and it is worth being direct about it. Notifuse is built and maintained by one person. Under AGPL, anyone could take the whole thing, run it as a paid service, and contribute nothing back — and the practical answer to "who pays for the next five years of security patches, provider integrations and Postgres upgrades" was nobody in particular. BSL closes that one door and leaves every other one open. It is the same step Sentry, HashiCorp, CockroachDB, MariaDB and Grafana each took at the point where the project became something people run in production and depend on, and it is a sign the project is being run as a business that expects to still be here in ten years rather than as a side project that might not be. Software you put your customer communications through should be boring about its own survival.

  We think the four-year conversion is the part that matters most, because it is what makes this reversible in your favour and not in ours. Nothing is withdrawn permanently. Every line published under BSL becomes AGPL on a clock that runs per version and does not depend on us still being here, still being solvent, or still being interested. If Notifuse disappeared tomorrow, the code you are running today becomes free software on schedule regardless.

  Practically, for most people, nothing changes. If you self-host without a licence key, you are unaffected by the licence and affected only by the five capabilities below. There is no telemetry gate, no activation, no account and no phone-home; verification of a key is offline against a signature compiled into the binary. `notification_center/` is MIT so you can embed it anywhere, and `web_analytics_sdk/` stays AGPL-3.0-or-later because it runs in your visitors' browsers. `LICENSING.md` sets out which licence applies where.

  One consequence for contributors: pull requests are not currently being accepted, and a contributor licence agreement (`CLA.md`) will govern them when they are. A project that is not purely AGPL cannot take patches under an inbound licence it has no right to relicense, and pretending otherwise would be storing up a problem for whoever inherits this.

- **Change**: Five capabilities now require a licence key. Notifuse stays free to run and to self-host, and an installation with no key keeps everything it has today except these: creating a **fourth workspace**; **granting permissions that are not full access** — setting a member's permissions, inviting a member with a restricted set, or creating an API key with a restricted scope; **provisioning a new SES tenant**; **adding or editing a translation of a template**; and **signing in through single sign-on**. The first four refuse at the moment you create or change something and answer 402 naming the capability that is missing; the fifth simply stops offering the SSO button.

  Nothing you already have is taken away, in any licence state. Restricted permissions already held by a member or an API key stay enforced exactly as granted — nothing widens to full access on upgrade. SES tenants already provisioned keep sending through their own tenant, and the send path contains no licence check of any kind. Custom domains keep resolving, so tracking links, unsubscribe URLs already delivered and customer-facing blogs stay up. Magic-code login always works and sessions in progress survive. Scheduled broadcasts, automations, webhooks and every integration keep running. An invitation issued while licensed is still accepted after the key lapses. Removing a member is always allowed — it is what revokes a leaked API key — and no workspace, contact, key or setting is ever deleted, hidden, disabled or made read-only. The console is never put into a restricted mode of any kind. An installation already holding more than three workspaces keeps every one of them; it simply cannot create another. In the console, a control the licence does not cover is greyed out before anything is pressed, with a notice naming the capability and the plan — narrowing a member's permissions, switching a translation on, switching SES tenant isolation on — and everything you already have stays visible and can be removed.

  Template translations are gated on **authoring** and on nothing else. Translations already saved keep being sent, in every licence state — the send path resolves them without asking about the licence — editing the rest of a template that carries them is never refused, and removing one is always allowed. What an unlicensed installation cannot do is add a language or change the content of one.

  **If you sign in with SSO, read this before upgrading.** On an installation running SSO without a licence covering it, the SSO button disappears from the sign-in page and everyone signs in with a login code instead. Nobody is locked out: an SSO account always carries a verified email address, magic-code login is available unconditionally in every licence state, and sessions already open are unaffected — the change is only visible at the next sign-in. The startup log says `sso_gated=true` when this applies, and the system settings panel says so next to the switch. Installing a licence that includes SSO brings the button back immediately, with no restart.

  Install a key by pasting it in Settings → Licence as the root user, or by setting `NOTIFUSE_LICENSE_KEY` — the environment variable wins over a stored key, and while it is set the console refuses to save one rather than storing a value that would lose to it at the next restart. Verification is offline against a signature compiled into the binary: no phone-home, no account, and nothing about your licence is sent to Notifuse to verify it. One key covers one deployment, meaning one Postgres database whatever the number of API containers. A key that reaches its expiry date keeps granting everything for a further 30 days before the installation falls back to free-tier limits.

  Connecting Zapier still mints its fixed, five-resource API key in every licence state: that scope is the product's, not a permission you chose, so no licence is needed for it.

- **Improvement**: Telemetry, when switched on, also reports `version`, `license_tier`, `oidc_enabled`, `rbac_custom` and `ses_tenant` — never a key, an organisation, an issuer or a tenant name — and `TELEMETRY=false` still turns all of it off.

- **Change**: The setup wizard no longer pre-ticks "subscribe to the Notifuse newsletter". Opting in is a choice you make, not one you have to undo; the switch is still there.

- **Improvement**: The web analytics browser SDK is now shipped as a static file next to the console and notification center bundles, instead of being compiled into the server binary, and the script served on `/na.js` now carries the licence notices of everything it bundles. Official Docker images behave exactly as before. If you build the server yourself and run the binary from outside the repository, copy `web_analytics_sdk/dist/notifuse-analytics.min.js` into a `web_analytics_sdk/dist/` directory beside it — the server looks for it relative to its working directory, and serves no `/na.js` at all when it is missing rather than serving a broken one.

- **Fix**: A broadcast could lose recipients without saying so. Sent counted the messages a provider had refused, so a campaign that missed a third of its audience still reported itself Complete, and the reason sat in a Logs column that read a field the API has never returned, over an SMTP client that had already thrown the server's explanation away. Sent now counts only what the provider accepted, a campaign reads "Completed — N failed", Logs shows the provider's own words, and a provider that starts refusing everything pauses the campaign and emails the workspace owners instead of quietly spending the remaining recipients' retries. Figures for past broadcasts shift accordingly, and the same correction applies to the Sent measure in analytics.

- **Fix**: A rejection that names the recipient — a mailbox that does not exist, a full mailbox — is no longer retried three times over generic SMTP, and no longer counts toward the circuit breaker that throttles the whole workspace. None of these were being recognised, so an imported list carrying a few dead addresses in a row slowed every other send.

- **Improvement**: Failed recipients are kept and can be retried. When every delivery attempt for a recipient was refused, the queue entry used to be deleted and there was no way to find who had missed the email, let alone send it to them. Those recipients are now held for seven days and a Retry button on the broadcast sends them the same message again — fix whatever the provider objected to first. Also available as `broadcasts.retryFailed`.

- **Security**: Cleared the high-severity findings a container scanner reports against the published image. `golang.org/x/crypto` moves to 0.55.0 (CVE-2026-56854) and `golang.org/x/net` to 0.58.0 (CVE-2026-46600) in both Go modules; neither vulnerable code path is reachable from Notifuse, which imports only `bcrypt` and `idna` from them, but the module version is what a scanner matches on. The runtime base image moves from `alpine:3.19` to `alpine:3.24`, which is the only way to clear CVE-2026-40200 in musl — 3.19 reached end of life in November 2025 and its image never received the patched package. A side effect worth knowing: the `psql` and `pg_dump` bundled in the image go from 16.11 to 18.6, so they now work against the PostgreSQL 17 server Notifuse runs on instead of refusing with a version mismatch.

- **Security**: Cleared the eight open Dependabot alerts. `google.golang.org/grpc` moves to 1.83.1 in both Go modules, closing CVE-2026-84304 — a stream of fragmented HTTP/2 DATA frames could exhaust the server's memory. The console's `@tiptap/core` moves to 3.31.2, so a `__proto__` key can no longer be turned into an executable DOM attribute by the blog editor's `mergeAttributes()`, and `fflate` moves to 0.8.3 in both front-ends (CVE-2026-45820, an infinite loop on a malformed ZIP64 archive). The other two, `browserslist` 4.28.8 and `@humanfs/node` 0.16.8, are build-time only.

## [39.1] - 2026-08-29

- **Feature**: Zapier can send. A Zap can now send one of your transactional notifications — an order confirmation, a password reset, a shipping update — picking the notification from a list, choosing who receives it, and filling the template's variables from whatever triggered the Zap. The template, the sender and the tracking stay in Notifuse; the Zap only supplies the recipient and the data. Sending creates the contact if the address is new, and updates it with any contact fields the Zap fills in. Giving the step your own message identifier makes it idempotent: sending again with the same one returns the original message instead of a second email, which is what protects a password reset when Zapier retries a step.

  This is why an API key created by connecting Zapier is now granted **Transactional** read and write. That verb is wider than sending a notification you configured: it also permits creating, editing and deleting transactional notifications, testing templates and providers, and relaying through the SMTP bridge. A leaked Zapier token can therefore send mail through your provider. Connections made before this release keep the narrower grant — add Transactional to the key in Settings → Team, which takes effect on its next request and does not change the token, so no Zap needs reconnecting. Message history remains unreadable to the key either way.

- **Improvement**: `transactional.send` on a workspace with no email provider configured now answers 400 naming that, instead of a 500 whose body said only "Failed to send notification" with the cause left in the server log. Other send failures — a provider that was down, rate-limited or rejected the message — still answer 500, because those are worth retrying.

- **Improvement**: The metadata you attach to a transactional send is now visible. `transactional.send` has always accepted a `metadata` object and kept it with the message, but nothing ever showed it back to you. Logs gains a Metadata column — hide it from the column picker if you would rather not see it — and previewing a message shows a Metadata tab when that send carried any. Only transactional sends carry metadata; broadcasts and automations never set it, so the column reads empty for those. Filtering the log by metadata is not part of this.

## [39.0] - 2026-08-18

- **Feature**: Zapier. Settings → Integrations lists Zapier beside your other connectors, and connecting it creates an API key scoped to just what a Zap needs. From there a Zap can react to what happens in Notifuse — a contact created, a list subscribed to, a segment a contact entered — or reach the other way and create contacts, update them and subscribe them to your lists. Each Zap you switch on registers its own webhook subscription, which appears in Settings → Webhooks marked as Zapier's; switching the Zap off in Zapier removes it for you. Deleting the Zapier integration revokes the key it created, so the Zaps using it stop.

- **Fix** (direct API usage only — the console sends every field its forms own): Endpoints no longer clear the fields your request left out. A call naming only a name could blank a broadcast's schedule and audience targeting, an integration's credentials, a notification's channels, an automation's workflow, a blog theme's files or a workspace's file-storage settings. They patch now: omit and the stored value stands, send and it replaces, send empty and it clears. `lists.update` is the exception — an omitted or null `is_double_optin` or `is_public` answers 400 instead of guessing, because turning off confirmed opt-in is a consent change.

- **Fix**: Four fields the console dropped on save. Editing a webhook subscription switched it off and deliveries stopped silently; saving system settings blanked the OIDC redirect URI, breaking proxied SSO callbacks; saving a template detached the integration that owned it, which no API call could undo; and unchecking a broadcast's data feed left it running.

- **Feature**: A webhook subscription can be scoped to particular lists or segments. List and segment events previously reached every subscription watching that event type, whichever list or segment they concerned, leaving the filtering to whatever received them. Naming the lists or segments you care about now keeps the rest from being sent at all. Leave it unset and the subscription keeps receiving everything, exactly as before.

- **Fix**: A webhook subscription's signing secret is no longer handed out by editing it. The secret is owner-only, but renaming a subscription — or simply switching it off and back on — answered with the whole subscription, secret included, to any member holding webhook write permission. It is now returned only when a subscription is created or its secret deliberately rotated, which remain the two moments you are meant to copy it.

- **Improvement**: Outbound webhooks are now safe on more than one instance. Notifuse is designed to run as a single instance, and a second one would pick up the same queued deliveries independently, so a receiver saw the same event two or three times with nothing to tell the copies apart. A delivery is now claimed by one instance before it is sent, so running several no longer duplicates them. Receivers that built their own duplicate filtering can keep it; it will simply stop firing.

- **Improvement**: `tracking_enabled` has been removed from the broadcast create and update endpoints. Nothing ever read it — email tracking is a workspace-level setting — so clients sending it were being answered with success and no effect. Drop it from your requests; tracking itself is unchanged.

- **Improvement**: Outbound webhooks stop hammering an endpoint that has stopped answering. A subscription whose deliveries keep failing is now switched off automatically and records why, so a webhook you find disabled can be told apart from one you disabled yourself, and an endpoint replying "410 Gone" is retired at once. Retiring one takes sustained failure rather than a burst: a receiver that is briefly unreachable during an import is retried, not switched off, however many deliveries it refuses in that moment. Switching a subscription back on clears its failure history. Deleting a subscription now also clears the deliveries still queued for it, which previously lingered for the whole retention window and crowded out live traffic.

- **Improvement**: `contacts.upsert` and `lists.subscribe` now report what they did. Upsert returns the stored contact as it ended up after the merge, and subscribe returns one entry per requested list with the membership status it landed in — which double opt-in, an earlier unsubscribe or a bounced address can each decide for you. Both are additions; the fields existing clients already read are unchanged.

- **Fix**: `customEvents.upsert` no longer relabels an event's origin. A later write always stamped its own source over the stored one, so an event bridged in from Web Analytics became API-sourced the first time any call touched it — and because the outbound-webhook trigger excludes analytics events by reading that same field, those rows then started fanning out to third-party webhook subscribers. A write now leaves an origin it was not asked to change.

- **Improvement**: `customEvents.upsert` answers with the event as stored rather than with the request you sent. The write keeps the fields your body left out and discards a write whose `occurred_at` is not newer than the one already recorded, so the request was never a reliable description of what the row ended up holding.

- **Improvement**: `segments.contacts` can return whole contact records instead of email addresses alone, most recently joined first, so building on a segment no longer costs a lookup per address. Pass `expand=contact` to ask for it; without it the endpoint answers exactly as before.

- **Improvement**: `contacts.upsert` and `contacts.import` accept any JSON value in a `custom_json_*` field. They refused anything that was not an object or an array, while `lists.subscribe` stored the same value happily — so the same contact body succeeded through one endpoint and failed with a 400 through another.

- **Fix**: Endpoints answer with the right status when a request cannot be served. A revoked API key and a resource that no longer exists both came back as a server error, which reads to any client as "this instance is broken" rather than "this credential is dead" or "that list is gone" — so integrations retried instead of reconnecting or moving on. Revoked keys now answer 401, missing resources 404 naming what was not found, and deleting a webhook subscription that is already gone succeeds.

- **Feature**: API keys can be scoped. When you create a key you can now choose which resources it may read and write, instead of every key holding the run of the workspace. Leave the permissions out and the key gets full access as before, and you can change a key's scope at any time without re-issuing it. Two to know before narrowing one: sending transactional email needs Transactional write, and Contacts write is also what permits deleting contacts.

- **Change**: Several endpoints now enforce the permission they always implied — contact timelines, list membership, analytics queries, provider tests and workspace details. Members invited before permissions existed hold read-only grants, so a few write actions they could perform will now be refused; an owner can restore them from the members screen.

- **Change**: Sending transactional email requires Transactional write, over the API and the SMTP bridge alike. Registering webhooks with an email provider is now restricted to owners, like the integration it belongs to. The task endpoints require the permission belonging to the task's own feature, and tasks can no longer be created directly.

- **Change**: New Segments and Webhooks permissions. The v39 migration grants them to existing members, API keys and pending invitations, so nothing loses access on upgrade — re-narrow a key if that is not what you want.

- **Improvement**: Notifuse refuses to start when its database has been migrated by a newer build than the one starting. Such a database used to be reported as up to date and the build served traffic against a schema it was never compiled against; startup now stops instead, naming both versions and the two ways out — deploy a build at least as new as the database, or restore a database stamped no higher. Plan upgrades around it: a rolling deploy has to replace every replica before the first one migrates, because an older replica restarting afterwards will not come back up, and rolling back to a previous image needs a database from before the upgrade, since there is no down-migration and nothing lowers the recorded version for you.

- **Fix**: Closed several ways to gain access you were not granted. Any member could invite someone with any permissions they chose, an API key's address could be used to sign in as a person, and removing a key reported success even when the key had not actually been revoked.

- **Improvement**: A refused request now answers "forbidden" and names the missing permission, instead of a server error. This reaches the contact, list, segment and webhook endpoints too, which previously answered a permission refusal with a server error.

- **Improvement**: Web Analytics no longer credits a visit to your own domain. A session that starts mid-visit — when the 30-minute inactivity window lapses on a tab left open, or on the visitor's next internal click — took whichever of your pages they arrived from as its referrer, so your own hostname appeared in the referrers report and the visit's real acquisition source was lost. A referrer on the same host as the landing page is now dropped and the session reads as direct; another host, such as a docs subdomain, is still a real referral. Rows already recorded keep their values.

- **Fix**: The console no longer opens in the wrong language. Every time you opened it, the language remembered in your browser and the one saved on your account were fetched at the same time, and whichever arrived second decided the interface — so it could come up in a language you had only ever tried out, intermittently, with the language button still naming the right one. Your saved language now always wins, and a language is only remembered when you actually pick one.

- **Improvement**: Open tracking no longer leaves an empty row at the bottom of your emails. The tracking image sat on a line of text, so every tracked email ended about eighteen pixels taller than its own layout — in Outlook, a sliver of blank space you could still scroll into below the footer. The row now takes no height at all. Nothing changes about how opens are counted.

## [38.0] - 2026-08-17

- **Feature**: Web Analytics — the Staminads feature set, rebuilt on PostgreSQL. A ~21 KB gzipped cookieless browser SDK (`/na.js`) streams sessions, pageviews and goals into monthly-partitioned tables per workspace, with engaged-time metrics (TimeScore, bounce rate), editable channel-attribution rules (40 defaults, with historical backfill), goals carrying a value and a declared type — purchase, subscription, lead, signup, booking, trial or other, because only your site knows which it is — 10 custom dimensions, geo resolution from a bundled MaxMind GeoLite2 City database, and a console section with Dashboard, Explore, Goals, Filters, Annotations and Settings tabs plus a live view. Visitors can be tied to a contact: `NotifuseAnalytics.identify(email, hmac)` attaches a verified address to a session — the signature is checked against the workspace secret, so only your own server can mint one — and an address it vouches for becomes a contact if it is not one already, while visitors arriving from a tracked email link are identified automatically with no code. An identified visitor's sessions and pageviews then appear on the contact timeline, any page openable in a side panel, and both navigation and goals are usable in segment conditions, with goals also able to trigger automations (navigation never does). Calling identify() is itself the opt-in: a workspace that wants anonymous reporting simply never calls it, and obtaining consent to store browsing history against a contact remains yours to do. Charts can be annotated — a launch, a price change, an outage — each pinned to the timezone it was entered in, and broadcasts annotate themselves the moment a send starts. An AI assistant answers questions about your own traffic from the same reports the dashboard draws, so its answers and the charts beside them can never disagree; it can also drive the screen — period, comparison, filters, Explore reports — needs an LLM integration configured under Settings → Integrations, and never groups or filters by visitor email address. The v38 migration adds the tables to existing workspaces and grants the new web analytics permission to existing members and pending invitations; the feature is off until enabled in a workspace's Web Analytics settings. For high-traffic installs, `compose.alloydb.yaml` runs the same schema on AlloyDB Omni's columnar engine.

- **Improvement**: A sent broadcast links straight to its web analytics reports. Two icons in the broadcast's header open the Explore and Goals tabs filtered to that broadcast's UTM campaign over its send window plus the following week, and every variation row carries the same pair narrowed to its own UTM content — so an A/B test's two creatives can be compared by what they did on the site, not only by opens and clicks. The links need a UTM campaign on the broadcast: without one they stay disabled, because filtering on an empty campaign matches every untagged visit rather than none. A broadcast that sets its own UTM content disables the per-variation links for the same reason, since every variation then ships that one value instead of its template's.

- **Improvement**: The General and Blog workspace settings now use the same floating save bar as Web Analytics. It appears only once something has changed, offering Discard and Save Changes plus a Cmd/Ctrl+S shortcut, and leaving the section with unsaved edits asks for confirmation instead of dropping them silently — so the save control is no longer stranded below the fold of a long form. Pressing Enter in a field no longer submits these forms; save from the bar or with Cmd/Ctrl+S.
- **Improvement**: Saving blog settings no longer erases the SEO canonical URL. The console never loaded the stored value into the form, so every save sent it back empty and the blog's `<link rel="canonical">` tag disappeared. The field is now populated from the saved settings.

- **Improvement**: Tracked email links are no longer altered or missed. Appending UTM parameters rewrote the entire query string — dropping pairs Go's URL parser rejects (`?sid=1;2`, `?discount=50%off`) and re-escaping the rest — while uppercase `<a HREF="…">` was skipped altogether, leaving those links with no click tracking, UTM parameters or identity token. Links are now matched case-insensitively and left byte-for-byte as authored apart from what Notifuse appends; per-link click reporting groups by the rewritten URL, so an affected link starts a new row from this release.

- **Improvement**: `analytics.query` no longer answers an empty breakdown with one invented row. A grouped query that matched nothing returned a single row with an empty dimension and zero measures, which reads as real data and hides a table's own empty state. Ungrouped totals still answer zero, because a KPI has to render a number.
- **Improvement**: A sign-in link that carries an email (`/console/signin?email=…`) no longer loses it on the first click. A stale token in the browser makes the console's opening `user.me` call fail, and the 401 handler redirected to a bare `/console/signin` — discarding the query string that page needs — so the visitor got an empty form and only the second click worked, once the token had been cleared. The redirect is now skipped when the browser is already on the sign-in page.
- **Improvement**: The console renders Ant Design's own strings in Japanese, Italian and Brazilian Portuguese. All three were offered in the language picker and their translations shipped, but the map that hands a locale to Ant Design covered only five languages, so date pickers, table filter and sort menus, pagination and empty states silently stayed English for them. Notifuse's own strings were translated throughout, which is why this read as a half-translated screen rather than a missing language.

- **Improvement**: Listing, editing and deleting transactional notifications now require the Transactional permission. The three endpoints checked workspace membership only, so a member whose transactional access had been revoked could still read the notifications, repoint one at a different template and delete it — the console offered the permission and the API ignored it.
- **Improvement**: `analytics.query` now covers the whole of a date range's last day. A `timeDimensions` range ending on a bare date stopped at that day's midnight, so a report ending today showed nothing for today and a single-day range came back empty — the console compensated by asking for tomorrow instead. Bounds given as an explicit timestamp are still used exactly as sent.

- **Improvement**: Integration credentials are no longer sent back to the browser. Editing an integration and leaving a credential field blank now keeps the stored one, so only a value you actually type replaces it.
- **Improvement**: A send that fails no longer stores its template data in clear. Recording the failure rewrote the whole message history row from the copy held in memory, which still carried the plaintext variables, overwriting the blob that was encrypted when the row was created — magic links, confirmation tokens and API keys included. Transactional and double opt-in sends were affected; broadcasts and automations record failures differently and were not. Rows already written that way are left as they are.
- **Improvement**: Deleting a contact now erases every copy of their address. Message history and inbound webhook events had their identifying column replaced with `DELETED_EMAIL` while the address remained inside the stored payload on the same row — both of which are returned by their list endpoints — and custom events, segment memberships and segment-queue entries were not cleaned at all.
- **Improvement**: Deleting a contact now cancels email already queued to them. Queued messages carry the address independently of the contact record, so a broadcast or automation send that had not yet drained would still arrive after the contact was erased.

- **Improvement**: A List Status node now renders in an automation's Flow Stats. It appeared there with no icon and no title, and all three of its branches were dropped, so everything downstream of it floated on the canvas disconnected from the flow it belongs to.

- **Improvement**: Text that had gone missing from three screens is back, in every language. Broadcast status badges and their tooltips rendered blank, the automation Add node menu listed raw keys like `list_status_branch` instead of node names, and the toast shown when single sign-on refuses a login carried no message at all. Each passed its translation function into a helper, which silently disabled it and left those strings resolving to nothing — translations most of them already had.

- **Feature**: Automation triggers can filter who enters. A trigger now takes **entry conditions** — the same builder segments use, over contact properties, list memberships, past activity and goals — so an event enrolls only the contacts that match. Set them in the trigger panel under Entry conditions. A contact who does not match is never enrolled, which differs from a Filter node after the trigger: that enrolls first and then exits, and with **Once per contact** it uses up the contact's single entry. A count of past activity includes the event that fired the trigger, so "opened at least 3 emails" enrolls on the third open.

- **Improvement**: Every automation node takes an optional description, not just the Filter node. It appears under the node's title on the canvas and in Flow Stats, so a flow of Email and Delay cards explains itself without opening each node. Removing a condition tree now asks for confirmation first.

- **Improvement**: Undo in the automation editor now works in whole edits rather than single characters. Typing in a text field — a webhook URL, a custom event name, a node description — recorded a step per keystroke, so Cmd+Z crawled back one letter at a time and a long edit could push earlier node and connection changes out of the 200-step history. A run of typing in one field is now a single step.

- **Improvement**: An automation's status and the database trigger that enrolls contacts for it are now kept in agreement. They were saved separately, so an automation could keep enrolling after being paused or deleted, or show Live and enroll nobody; enrollment now checks that the automation is live, and two people acting on the same automation at once no longer silently undo each other.

- **Fix**: In the Blog and Email AI assistants, a reply that only used a tool and wrote no text left the conversation in a state the AI provider rejected, so the next message failed. The conversation is now repaired before it is sent.
- **Fix**: `user.me` answers 500 instead of 401 when it cannot verify a session at all. A transient database error was reported as an expired session, and the console deletes the stored token on any 401 — signing people out over a blip.
- **Fix**: Duplicate rows are recognised on a PostgreSQL server running a non-English locale. They were detected by matching the driver's English error text, which PostgreSQL translates according to `lc_messages` — so on a French or Japanese server single sign-on reported an account already linked to another identity as a generic “sign-in failed, please try again”, re-running the setup wizard failed instead of accepting the root user it had already created, and creating a template whose id was already taken answered a bare 500 rather than saying which id clashed. Detection now keys off the SQLSTATE, which no locale changes.
- **Fix**: The transactional notification endpoints now answer 403 when a member lacks permission, instead of a 500 — or, when the denial came from the template check, a 400 blaming the template (`invalid template for channel email: Insufficient permissions…`). `transactional.testTemplate` went further and answered 200 with the denial buried in the response body; it also answers 404 again for a template that genuinely does not exist.
- **Fix**: The blog feed no longer compresses its response for a client that refused compression. `Accept-Encoding: gzip;q=0` is an explicit refusal, and the feed read it as consent.

## [37.3] - 2026-08-06

- **Fix**: A broadcast that was interrupted once no longer displays that error for the rest of its send. Recording why a run was cut short — which now happens on every restart, since an interruption stops consuming the retry budget — wrote a reason that nothing cleared until the whole broadcast finished, so a send progressing perfectly well kept showing a red error from a restart that happened slices ago. The reason is now cleared when the task is claimed again, and still shown while the task is waiting to resume.

## [37.2] - 2026-08-05

- **Improvement**: A broadcast no longer dies when the connection that triggered it goes away. Task execution ran on the triggering HTTP request's context, so the dispatcher's own 53s client timeout — only 3s above a 50s broadcast slice — cancelled the run mid-batch, aborting the enqueue transaction and surfacing as `sql: transaction has already been committed or rolled back` followed by a misleading `[BROADCAST_NOT_FOUND] ... context canceled`. Execution is now bounded by the task's own deadline instead of the caller's connection, and each dispatch waits for as long as its task may legitimately run rather than a fixed 53s (which also silently truncated the 300s segment-recompute tasks).
- **Improvement**: `max_retries` is now a consecutive-failure budget instead of a lifetime one. It was never reset, and *pausing* a broadcast counted as a failed attempt, so three pause/resume cycles — or three transient failures hours apart during a long send — permanently killed a broadcast. A run interrupted by a restart or a hung-up caller no longer consumes the budget at all, and resuming a broadcast clears it.
- **Improvement**: A failed batch enqueue no longer skips recipients. The sender reported the whole batch as processed even though its single transaction had written nothing, so the orchestrator advanced past those contacts and they were never mailed — with every enqueue failing, a broadcast would march through its entire audience and still report itself as sent. The batch is now retried from the same cursor.
- **Improvement**: A broadcast interrupted past its retry limit is now paused with a reason, and resumable from where it stopped, instead of being stranded. The write that finalised its status ran on the very context whose cancellation caused the failure, so it silently did nothing and left the broadcast stuck in "sending" for good with its task dead.
- **Improvement**: An A/B test whose first sending run was cut short — a transient database error, a restart — could then send the **entire audience** as a single blast with variations mixed, instead of only the test sample, and leave the broadcast stuck in "testing" with no way forward. The run that opens a test phase records the phase in the task's state, but a failed run saves no state, and the next run had no way to recover the phase from the broadcast's own status.
- **Change**: `GET /api/cron` returns `202 Accepted` immediately instead of holding the caller open for the whole run, restoring the behaviour external cron setups relied on before in-process execution landed. A caller that gives up no longer cancels the tasks it started, and overlapping triggers are ignored while a run is in flight.

## [37.1] - 2026-08-04

- **Feature**: Amazon SES integrations can isolate their sending reputation. Notifuse provisions a tenant per integration with its own suppression list and associates the configuration set and sender identities with it, so one workspace's bounces can no longer pause sending or suppress recipients for another. Sends moved to the SES v2 API, which is the only place the tenant parameter exists. Isolation can be switched off again at any time — sends revert to the shared reputation on the next message, while the tenant keeps its suppression list for when it is switched back on. An existing tenant and configuration set can be used instead under Advanced, and everything is off by default — AWS bills per tenant per month (#400)
- **Fix**: Emails sent with both CC and BCC through Amazon SES dropped their CC recipients. The attachment path wrote a `Cc:` header but built the envelope from the To and BCC addresses only, so the CC recipients were never actually delivered to — the message looked correct in the inbox of everyone who did receive it.
- **Fix**: Amazon SES sends no longer look up the configuration set on every message. AWS allows that call once per second per account and region, so any send rate above one per second was throttled, and a throttled lookup silently sent the message with no configuration set at all — losing its delivery, bounce and complaint tracking. The name is now recorded when webhooks are registered, and the lookup that remains for older integrations is memoised and de-duplicated.
- **Fix**: Updating an email integration through the API no longer erases server-managed SES state. `workspaces.updateIntegration` replaced the whole provider object, so any client whose payload omitted them wiped the inbound topic ARN — breaking stop-on-reply — along with the configuration set and tenant names. These fields are now preserved server-side.
- **Fix**: Unregistering webhooks on an Amazon SES integration no longer deletes the configuration set when a tenant sends through it, which would have made every subsequent send fail. Deleting the integration now removes the whole set of provider resources — the configuration set and, for a Notifuse-managed tenant, the tenant itself — in the order AWS requires, so nothing is left billing after the integration is gone. Reading webhook status also no longer crashes when the configuration set exists with no event destination, which is the normal state of an operator-supplied one.

## [37.0] - 2026-08-02

- **Security**: Segment and automation conditions that filter contact-timeline events by a field value built their SQL by splicing the field name straight into the query text. A crafted `field_name` could close the quote and append arbitrary SQL, and the segment preview count turned that into a boolean oracle — any workspace member could read any table in their workspace database. JSONB keys are now bound as query parameters, and workspace migration v37 recompiles stored segment queries so already-saved segments are repaired without being re-saved.
- **Feature**: Goal conditions can be negated. A segment or automation filter can now say "has **not** purchased in the last 30 days", which also matches contacts with no matching events at all. This was previously inexpressible: the condition compiles to an aggregate grouped by contact, so a contact with zero events produced no group and could never satisfy it — meaning a "count is 0" condition silently matched nobody, and comparisons like `sum ≤ 1000` silently excluded everyone who had never converted (#399).
- **Feature**: Goal conditions can filter on the event name, the goal name and the event's own `properties` payload, instead of only the seven goal types. The goal-name filter was already supported by the API but had no input in the console (#399).
- **Feature**: Contact datetime properties gain a "not in the last X days" operator. It deliberately includes contacts whose date was never set — someone who never converted has not converted in the last 30 days either — where a plain negation would silently drop them (#399).
- **Feature**: The segment editor counts matching contacts while a condition is still open in its form, instead of only once it has been confirmed. The count refreshes on its own as the condition's inputs change, and keeps the last valid number on screen — dimmed — while a condition is too incomplete to be counted.
- **Fix**: Changing the timeframe operator of a segment or automation condition no longer carries the previous operator's values over. Switching "in date range" to "in the last X days" kept both dates, so saving failed with `in_the_last_days requires 1 value` — and coming from a single date it parsed the year, quietly meaning "in the last 2026 days". Switching the other way silently reused the range's start date. The values are now cleared when the operator changes.
- **Fix**: Custom events whose `event_name` exceeded 37 characters could not be created at all. The timeline trigger writes `custom_event.<event_name>` into `contact_timeline.kind`, which was `VARCHAR(50)`, and because the trigger runs after insert the overflow aborted the whole event ingestion. Workspace migration v37 widens the column.
- **Fix**: Workspace migration v37 could abort startup with `cannot alter type of a column used in a trigger definition`. PostgreSQL refuses to widen `contact_timeline.kind` while any trigger depends on the column, and every live automation installs one whose WHEN clause reads it — a single active automation in any workspace was enough to stop the server from booting, on every restart. The migration now drops the dependent triggers, widens the column and recreates them unchanged in the same transaction.

## [36.1] - 2026-08-01

- **Fix**: Deleting a workspace no longer revokes the application user's privileges on the *system* database. The revoke statements applied to the connected database rather than to the workspace being deleted, so afterwards authentication failed with `permission denied for table users` (superuser deployments, the default, were unaffected). Workspace databases are now removed with a single `DROP DATABASE ... WITH (FORCE)` and the system-database cleanup runs in one transaction. To repair an already-affected install, connect to the system database and run `GRANT ALL ON ALL TABLES IN SCHEMA public TO <db_user>;` plus the same for `ALL SEQUENCES` (#396)
- **Fix**: `templates.create` and `templates.update` no longer crash the request when the `email` object omits `visual_editor_tree`. Validation called a method on the missing tree and panicked, so the connection was dropped and API clients behind a reverse proxy saw a bodyless `502 Bad Gateway`; such payloads now return `400` naming the missing field and pointing to the code-mode alternative (`editor_mode: "code"` with `mjml_source`). Also applies to per-language `translations` entries (#401)
- **Fix**: Applying preview text to a template whose MJML already contains a self-closing `<mj-preview />`, or an `mj-preview` carrying attributes, no longer injects a *second* preview element. Only the plain `<mj-preview>` form was recognised, so the other two shapes were treated as "no preview present" — the attribute form shipped two preheader blocks with the stale text still in the first, and a bare `<mj-preview />` (which an `mj-liquid` block can emit) was duplicated instead of filled. Both shapes are now matched, attributes are preserved, and a self-closing tag is expanded in place (#394)
- **Fix**: Preview text containing Liquid no longer breaks sends for code-mode templates, and preview or title text that renders to a value containing `<` or `>` no longer fails compilation. Code-mode templates escaped the preview text *before* rendering it, so a feed value containing `&` (e.g. a "News & Updates" subject) aborted the whole send with an XML parse error, and Liquid comparisons such as `{% if a > b %}` silently evaluated the wrong branch because the operator had been entity-encoded. Separately, `<` and `>` were escaped with named entities that the MJML parser decodes back into markup before parsing, so an `mj-preview` or `mj-title` block whose Liquid resolved to a value containing angle brackets failed to compile (#394)
- **Fix**: Liquid in a template's *Preview Text* is rendered again at send time for visual-editor templates whose body has no `mj-preview` block — the common case for console-built templates. The preview text was spliced into the MJML after Liquid processing had already run, so expressions like `{{ global_feed.subject }}` reached recipients literally in the inbox preview text; the injected value is now rendered through Liquid first, and malformed Liquid in preview text surfaces as a compile error instead of being sent raw. Rendered preview values containing `<`, `>` or `&` no longer break the send either: the injected text is escaped with numeric character references, which survive MJML parsing where the named `&lt;`/`&gt;` entities are decoded back into markup (#394)

## [36.0] - 2026-07-10

- **Feature**: Transactional email attachments support a per-attachment `content_id` for inline images (e.g. per-recipient QR codes) — set `disposition: "inline"` plus `content_id` and reference the image from the template as `<img src="cid:...">`. Works across all email providers; inline images are assembled in a `multipart/related` MIME subtree on Amazon SES (previously they could show up as dangling attachments in Gmail/Outlook) and the SMTP provider now emits the RFC 2045 angle-bracketed `Content-ID` header that strict clients like Outlook require (#393)
- **Fix**: SMTP connections on port 465 now use implicit TLS (SMTPS). Workspace SMTP integrations, the setup wizard's "Test SMTP Connection", and system emails (magic codes, invitations, alerts) always spoke plaintext-first SMTP — waiting for a greeting that an SMTPS server never sends before negotiating STARTTLS — so a port-465 + TLS configuration hung or timed out. With TLS enabled and port 465, the client now performs the TLS handshake immediately after connecting and skips STARTTLS. TLS on any other port still negotiates STARTTLS, and `use_tls=false` remains plaintext, including on port 465. The TLS handshakes in the raw SMTP sender (both implicit and STARTTLS) are also now bounded by the dial timeout instead of hanging indefinitely on an unresponsive server (#385)
- **Fix**: OIDC sign-in no longer permanently fails with IdPs that omit the `email_verified` claim (Microsoft Entra ID, Cloudflare Access): an absent claim decoded as `false` and rejected every first login. Setting the new env-only `OIDC_ALLOW_UNVERIFIED_EMAIL=true` (default `false`) accepts first logins whose id_token omits the claim; an explicit `email_verified=false` is still always rejected, and the rejection log now names the flag to set (#388)
- **Fix**: Enabling OIDC through the setup wizard persisted `oidc_scopes="openid"` (the wizard has no scopes field), and that stored value overrode the `openid email profile` default at boot — authorize requests then lacked the email/profile scopes, so IdPs returned tokens without an email. The wizard and the settings screen now persist the full default when scopes are left empty, and the v36 system migration heals existing rows still holding the bare legacy value (when a row is healed the server restarts once so the change takes effect immediately) (#389)
- **Feature**: Segments and automation conditions can now target link clicks by broadcast and by URL. A "clicked email" timeline condition can be scoped to a specific broadcast and/or to a clicked link, where the link is matched as a case-insensitive substring of the destination URL (e.g. `/pricing` matches `https://acme.com/pricing?utm_campaign=summer`). This makes segments and automation filters like "clicked the pricing link in the Summer Sale broadcast" possible; it builds on the per-link click data already recorded in `message_history.clicked_links`, so no migration is needed (#339, #311).
- **Fix**: Viewing the contacts of a segment no longer returns a server error. The `segments.contacts` endpoint ordered by a `created_at` column that `contact_segments` does not have, so every request failed; it now orders by `matched_at` (when the contact joined the segment).
- **Fix**: Removed the "Photo URL" option from the automation *contact updated* trigger's field list — contacts have no photo-URL field, so an automation filtered on it could never fire.
- **Fix**: Segment/automation conditions that filter contact-timeline events by a field value now work. The query builder referenced a non-existent `metadata` column on `contact_timeline` (event fields live in the `changes` JSONB as `{field: {old, new}}`), so any such condition failed at SQL execution; it now reads the field's new value from `changes`.
- **Fix / Change**: The contact timeline now records email engagement events in the same dot notation as the rest of the timeline and the webhooks — `email.opened`, `email.clicked`, `email.bounced`, `email.complained`, `email.unsubscribed`, plus `email.sent` and `email.updated` — replacing the old `open_email` / `click_email` / `insert_message_history` / `update_message_history` names. This fixes automations triggered by an email engagement event, which previously never fired because the trigger listened for `email.clicked` while the timeline stored `click_email`. Workspace migration v36 renames existing timeline rows, rewrites stored segment definitions (both the tree and the compiled query) and regenerates the triggers of already-live automations, so segments and automations keep working without needing to be re-saved. The `email.sent` and `email.delivered` options were removed from the automation trigger list — they could never fire, and an `email.sent` trigger would loop an "every time" automation that sends email. (#339)
- **Security**: `golang.org/x/crypto` is pinned to 0.52.0 in both Go modules, closing the SSH-related advisories (12 critical/high) flagged by Dependabot.
- **Fix**: Automation email nodes now display the selected template's name on the canvas for non-marketing templates (e.g. `welcome`). The canvas resolved names from a reference list restricted to `category: 'marketing'`, while the node picker lets you select an email template of any category — so a validly selected non-marketing template fell back to the generic "Template set" label; the reference list is no longer category-restricted (#391).
- **Change**: Mailjet can now only be used as a transactional email provider, not a marketing one, because the Mailjet API overwrites unsubscribe links and breaks Notifuse's unsubscribe links. Newly assigning Mailjet as the marketing provider is rejected at settings-save, and marketing sends are refused at provider resolution — so workspaces that already had Mailjet assigned keep saving unrelated settings normally, but their broadcasts fail with a clear error until they switch the marketing provider.

## [35.1] - 2026-07-08

- **Security**: Bumped `golang.org/x/crypto` to 0.52.0 in both Go modules to resolve the SSH-related advisories (12 critical/high) flagged by Dependabot.

## [35.0] - 2026-07-03

- **Fix**: The contacts multi-select no longer gets out of sync when deleting via the row's ⋯ menu — clicking a dropdown item invisibly toggled the row's selection (the click bubbles through the React portal to the row's select-on-click handler), and a deleted contact was never removed from the selection, leaving a phantom "N contacts selected" bar whose stale emails a later bulk *Add to list* would even re-create via upsert (#374).
- **Feature**: Broadcast reports now show a per-link click breakdown — total clicks and unique clickers per destination URL (UTM parameters kept, since they are commonly used to tell links apart). Clicks are recorded per URL in a new `message_history.clicked_links` JSONB column added by workspace migration v35; recording starts immediately after the upgrade, including for emails already sent (the destination URL is embedded in their tracking tokens), so the breakdown only covers post-upgrade clicks and legacy `/visit` links remain aggregate-only (#339, #311).
- **Fix**: One-time authentication emails (the built-in Supabase notifications: magic link, signup confirmation, invite, recovery, email change) are no longer rewritten through the click-tracking redirect — their links previously depended on the API being up and could be consumed by mailbox link scanners before the user clicked. Transactional notifications gain a tri-state `tracking_mode` (inherit the workspace setting, or disabled — which also suppresses UTM rewriting); an absent field on update keeps the stored value so partial edits cannot wipe an opt-out, and migration v35 sets `disabled` on existing Supabase notifications.
- **Fix**: A/B-test broadcasts no longer attribute most recipients' link clicks and `{{ utm_content }}` values to the wrong variant. When no explicit `utm_content` was set, the first processed recipient's template ID was written back onto the shared broadcast object and frozen for every later recipient — and in batch sends the template data even lagged one recipient behind the rewritten links. `utm_content` is now computed per recipient from the variant actually chosen for them, and `utm_term` is applied consistently across both send paths.
- **Fix**: The automation *Add to List* node no longer fails silently. Its "Subscribed" option stored an invalid `subscribed` status that the backend rejected (only `active`/`pending` are valid), so contact journeys stalled at that node with no visible error. The editor now stores `active`, node configurations are validated when the automation is saved so an invalid status is caught immediately, and a data migration repairs existing automations, contact lists, and timeline entries that still carry `subscribed` (#376).
- **Improvement**: Concurrent template edits no longer silently overwrite each other. Template saves were last-writer-wins, so a save based on a stale revision clobbered newer changes. The editor now sends the revision it was based on and the server rejects a stale-base save with `409 Conflict`, prompting to reload the latest or overwrite. Covers the email template, blog post, and transactional-notification editors (#378).
- **Security**: Bumped the console's `echarts` dependency to 6.1.0 to resolve a cross-site scripting (XSS) advisory (GHSA-fgmj-fm8m-jvvx) flagged by Dependabot.
- **Fix**: Resolved intermittent `pq: password authentication failed` / "failed to get workspace connection" errors under load. The workspace connection manager health-check-pinged the cached pool on every query and evicted, closed, and rebuilt it (re-hitting the `postgres` admin database) on any slow ping or transient blip; it now reuses cached pools and creates them without a global lock (#380).
- **Fix**: Adding a contact (or adding a contact to a list from the details drawer) now refreshes the contacts list immediately instead of requiring a hard page reload. The "Add" contact drawer never invalidated the React Query cache on success, and the "add to list" action only refreshed the contact details — both now invalidate the contacts list (and total count) so the new contact appears right away (#364).
- **Improvement**: Faster email rendering — Liquid engines are now reused across blocks via a pool instead of being rebuilt for every block, and constant regexes are compiled once, cutting per-block Liquid processing time by ~3× (~8× under concurrent sends) during broadcasts (#381).
- **Improvement**: AI Email Designer reliability with reasoning models (e.g. DeepSeek) — thinking now streams into a collapsible panel, the preview refreshes immediately after AI edits, a generated email that doesn't compile surfaces the MJML error instead of silently looking successful, hitting the token limit shows a non-destructive warning instead of wiping the answer, and OpenAI-compatible integrations gain a reasoning-effort selector (#363).
- **Feature**: Search templates by name on the templates list — a debounced name search beside the category filter, persisted in the URL, mirroring the broadcasts search (the already-loaded list is filtered client-side).

## [34.1] - 2026-06-25

- **Fix**: Workspace SMTP integrations now connect to servers that advertise only `AUTH LOGIN` (such as Azure Communication Services) — the raw SMTP sender hardcoded `AUTH PLAIN` and was rejected with a 504 before credentials were ever checked. It now reads the AUTH mechanisms advertised in EHLO and uses LOGIN when PLAIN isn't offered, preferring PLAIN when both are available (#368).
- **Fix**: Unsubscribing from the notification center works again. The widget's "Unsubscribe" action and per-list toggle (and the console) now post to a dedicated `/unsubscribe` endpoint, while `/unsubscribe-oneclick` is reserved for the RFC 8058 mail-client one-click carried in the `List-Unsubscribe` header (it still accepts the legacy JSON body as a backward-compatible shim). When v34.0 made `/unsubscribe-oneclick` strictly RFC 8058 for the Gmail/Yahoo one-click fix, the notification center's JSON request was rejected with `400 "Invalid request"` and contacts stayed subscribed (#371).
- **Fix**: A freshly installed root account no longer crashes the console on first login. Before any workspace existed, `user.me` returned `"workspaces": null` instead of `[]` for the `ROOT_EMAIL` user — the root path returns the workspace list straight from the database, which is a nil slice when empty — and the console crashed with `Cannot read properties of null (reading 'length')` instead of redirecting to workspace creation. The repository now returns an empty (non-nil) slice so the API always serializes `[]`, and the console normalizes a null `workspaces` to an empty array as a safeguard (#367).
- **Fix**: An `mj-button` (or `mj-social`) whose inner padding was edited in the visual editor no longer vanishes in Gmail — the inner-padding object was compiled into the CSS as a Go map literal (`padding:map[bottom:0px top:0px]`) that strict clients reject; it now compiles to a valid CSS shorthand, and the editor no longer stores padding as an object (#369).

## [34.0] - 2026-06-20

- **Feature**: Single Sign-On via OpenID Connect (OIDC) alongside magic-code login — off by default and enabled per deployment with `OIDC_*` env vars, the setup wizard, or Settings → SSO (client secret encrypted at rest), so the sign-in page shows an SSO button only when it is turned on. Invited-users-only by default with opt-in just-in-time provisioning gated by a verified-email domain allowlist; identities are keyed on the durable issuer+subject pair (never email alone) and login still requires a workspace invite or `ROOT_EMAIL` for access. Uses Authorization Code + PKCE and works with any compliant provider (Google Workspace, Keycloak, Okta, …); adds the `federated_identities` system table (migration v34).
- **Fix**: One-click unsubscribe (RFC 8058) now works end-to-end. The `/unsubscribe-oneclick` endpoint takes its parameters from the `List-Unsubscribe` URL query string — it previously tried to JSON-decode the POST body and rejected every mail-client request with `400 "Invalid request body"`. The emitted URL now also carries the `email_hmac` the endpoint verifies. And the endpoint no longer applies User-Agent bot detection, which silently dropped the automated POSTs that Gmail/Yahoo/Apple (and tools like `curl`) actually send (returning `200` while leaving the contact subscribed); it instead requires the RFC 8058 `List-Unsubscribe=One-Click` body token to deflect bare prefetch/scanner POSTs (#362).
- **Feature**: Google Gemini is now a selectable LLM provider for the AI agent (blog & email generation), alongside Anthropic and OpenAI — configure it under Settings → Integrations with a Gemini API key and model (default Gemini 3.1 Pro); when multiple LLM integrations are configured, a provider dropdown in the AI chat selects which to use.
- **Feature**: Search broadcasts by name and filter by status on the broadcasts list — a grouped status filter (All/Draft/Scheduled/Sending/Sent/Failed) plus a debounced name search beside it, both persisted in the URL; the `broadcasts.list` API now accepts multiple statuses and a name search (#335).

## [33.0] - 2026-06-16

### Database Schema Changes

- Migration v33.0 (workspace): adds `message_history.smtp_message_id` (with a partial index) for reply matching, `automations.exit_on_reply`, a partial unique index on `inbound_webhook_events` to dedup replayed replies, and redefines the `track_inbound_webhook_event_changes()` trigger so inbound events of type `reply`/`auto_reply` surface on the contact timeline as `email.replied`/`email.auto_reply`. Column adds are nullable/constant-default (instant, no table rewrite).

### Features

- **Feature**: Stop-on-reply for automations (#346). When a contact replies to a sequence email, the journey stops. Replies are ingested via a new public endpoint `POST /webhooks/email/inbound?workspace_id={id}&integration_id={id}` (Mailgun first; provider-agnostic parser registry for the rest). For Mailgun, the inbound Route that forwards replies to this endpoint is now created automatically by the same **Register Webhooks** action used for delivery/bounce webhooks (only the DNS MX records remain a manual step); the route is non-preemptive (no `stop()`, lower priority) so it never silently overrides other inbound consumers on a shared Mailgun domain. The public endpoint is rate-limited per source IP and per workspace, and permanent client errors return 4xx (not 5xx) so providers don't retry-loop. Inbound mail is classified so bounces and out-of-office auto-replies never count as a reply. A genuine reply is matched to the send strictly by `In-Reply-To`/`References` → the `Message-ID` stored at send time (persisted before the email is dispatched so even an instant reply matches), which both identifies the contact and scopes the exit to the exact automation that sent the replied-to email; replies that don't match a stored send are ignored, and a replayed/duplicate reply is deduplicated so it can't re-exit a re-enrolled journey. The matched reply is recorded on the contact timeline as `email.replied` and — when the automation has **Exit on reply** enabled — exits the contact's journey (bounded to journeys entered before the reply). The stop is enforced by a layered guarantee (event-driven interrupt + an active-guarded optimistic lock on the executor's happy *and* error paths + a just-in-time guard in the email queue worker) so it holds whether the contact is mid-delay or the next email is already queued, and a concurrent exit is never resurrected by a retry. The feature is free for workspaces that don't enable it (no extra per-send queries or index maintenance).
- **Feature**: Stop-on-reply also supports **Amazon SES** — inbound replies arrive as RSA-signature-verified, topic-bound Amazon SNS notifications; **Register Webhooks** auto-provisions the SNS topic + a coexistence-safe SES receipt rule (scoped to verified identities, region-validated), and the Message-ID SES returns at send is captured and matched host-independently (#346).
- **Feature**: `ROOT_EMAIL` now accepts multiple comma/semicolon-separated emails, so a shared self-hosted instance can have more than one root administrator without displacing the first. Root-gated actions (workspace creation, system settings, root HMAC sign-in) now check list membership instead of a single equality, and a user row is created on startup for every listed root so each can sign in immediately. Matching is case-sensitive and a single email behaves exactly as before. The console System Settings drawer edits the list as tags; the setup wizard still establishes the primary (first) root. Example: `ROOT_EMAIL=alice@example.com,bob@example.com` (#361).

### Fixes

- **Fix**: Translated email templates now send with their own inbox preview text (preheader) instead of the default language's. The inbox preview is rendered from the `mj-preview` block embedded in the email tree, but the metadata-sync that stamps it from the `subject_preview` field only ran for the default template — never for translations — so a translation kept the preview value it was cloned with, even after its preview was edited and saved. The sync now stamps every language variant, and all send paths (broadcast, automation, transactional) additionally inject each resolved variant's `subject_preview` at compile time, which also corrects already-saved translations without a re-save (#359).

## [32.3] - 2026-06-01

- **Security**: Broadcast data-feed endpoints (`broadcasts.refreshGlobalFeed`, `broadcasts.testRecipientFeed`) are no longer a server-side request forgery (SSRF) vector and now require `broadcasts:write`. The data-feed fetcher used a plain HTTP client with no address validation, so any authenticated workspace member — including a read-only member — could make the server fetch an arbitrary URL (internal services, the private network, or the cloud instance metadata endpoint) and read back the JSON response. The fetcher now uses the SSRF-safe client already used for favicon detection (dial-time rejection of private/loopback/link-local/reserved ranges, redirect re-validation, DNS-rebinding protection), and both service methods enforce the same write permission as broadcast creation. Trusted self-hosted deployments that intentionally fetch feeds from their internal network can opt out with `BROADCAST_DATA_FEED_ALLOW_PRIVATE_HOSTS=true`.
- **Security**: All broadcast operations now enforce workspace permissions. Previously only create/get/refresh/test were permission-checked, so any workspace member — including a read-only member — could update, delete, schedule, pause, resume, cancel, send, and select A/B winners for broadcasts. Mutating operations now require `broadcasts:write` and listing/test-results require `broadcasts:read`; unauthorized requests receive `403 Forbidden`.
- **Fix**: The task scheduler now executes due tasks in-process when the internal scheduler is enabled (`TASK_SCHEDULER_ENABLED`), instead of dispatching them over HTTP to its own `/api/tasks.execute` endpoint. In single-instance deployments where the app cannot reach its own public URL (e.g. a pod that is itself the load balancer's backend), the self-call failed with `connection refused` and left `send_broadcast` and other tasks stuck `pending`; HTTP fan-out is still used when the scheduler is disabled (external cron).
- **Fix**: Selecting a different email node in the automation editor now refreshes the config panel — the shared template selector (`TemplateSelectorInput`) cached the first template it resolved and ignored later changes to its controlled `value`, so switching between email nodes kept showing (and appearing to edit) the first node's template (#353).
- **Fix**: Test emails sent from the template editor now honor the template's Reply-To — the `transactional.testTemplate` path built the message from the modal's options only and never fell back to the template's `reply_to`, so test emails arrived without a `Reply-To` header (real automation/broadcast/transactional sends were already unaffected); an explicit Reply-To from the modal's Advanced options still takes precedence (#355).
- **Fix**: Workspace members with the `workspace` write permission ("full access") can now manage contact custom field labels. Previously both the Settings → Custom Fields controls and the underlying save were gated to workspace **owners** only, so full-access members had no way to add or edit field labels (#354). Custom field labels are now managed via a dedicated, permission-checked endpoint `POST /api/workspaces.setCustomFieldLabels` (granular `workspace:write` instead of owner role), mirroring the template-blocks pattern. As a side effect, `workspaces.update` no longer writes custom field labels — so an owner saving general settings can no longer clobber labels set by a member.
- **Fix**: Workspace members with the `blog` write permission can now manage blog settings — enabling the blog and editing its title, SEO, pagination, and feed configuration. Previously both the Settings → Blog editor and the underlying save were gated to workspace **owners** only, so a delegated "blog manager" granted `blog:write` could publish posts and themes but could not enable the blog or change its settings. Blog settings are now managed via a dedicated, permission-checked endpoint `POST /api/workspaces.setBlogSettings` (granular `blog:write` instead of owner role), mirroring the custom-field-labels pattern. As a side effect, `workspaces.update` no longer writes blog settings — so an owner saving general settings can no longer clobber blog config set by a member.
- **Fix**: Broadcasts to a double opt-in list no longer reach contacts who never confirmed — recipients whose `contact_list` status is `pending` are now excluded from both the recipient count and the send (#344).
- **Fix**: Typing into a button's text editor in the email builder no longer puts each character on its own line — StarterKit's `TrailingNode` was enabled in the button's paragraph-less inline schema, where it falls back to `hardBreak` and appended a `<br>` after every keystroke; it is now disabled for the inline editor (#352).
- **Improvement**: `{{ workspace.base_url }}` / `{{ workspace.website_url }}` now render in the template preview — the `/api/templates.compile` endpoint injects the workspace object server-side (filling only missing keys, so historical message snapshots are preserved), so any API consumer gets it, not just the console, and the Preview tab no longer renders `website_url` as empty (#342).
- **Refactor**: Extracted shared `WorkspaceSettings.ResolveEndpoint` and `BuildWorkspaceTemplateVars` helpers, replacing ~8 duplicated copies of the tracking-endpoint resolution and `workspace` template-object construction across the send and preview paths.

## [32.2] - 2026-05-31

- **Feature**: Exposed `{{ workspace.website_url }}` in email templates — the workspace's public Website URL (trailing slash trimmed), distinct from `{{ workspace.base_url }}` (the tracking endpoint) — so templates can compose application links like `{{ workspace.website_url }}/users/verify/xxx` instead of pointing at the tracking domain (#342).

## [32.1] - 2026-05-29

- **Feature**: Exposed `{{ workspace.base_url }}` in email templates — the resolved Custom Endpoint URL (or the default API endpoint), trailing slash trimmed — so templates can compose links from relative paths like `{{ workspace.base_url }}/users/verify/xxx` (#342).
- **Security**: Bumped `liquidjs` to 10.27.0 in console to clear 6 Dependabot alerts (critical RCE, ReDoS in `strip_html`, `date` filter padding DoS, `{% render %}` `ownPropertyOnly` bypass, empty `{% for %}` renderLimit bypass, and `strip_html` newline XSS); `npm audit fix` also cleared transitive `brace-expansion` and `ws` advisories.
- **Fix**: Mailgun webhook registration no longer fails with `400` on domains shared with other services — Notifuse now merges its callback URL into each event's existing URL set via `PUT` (up to Mailgun's limit of 3 per event) instead of always `POST`ing, and unregistering removes only its own URL while preserving other consumers' (#340).

## [32.0] - 2026-05-22

### Database Schema Changes

- Migration v32.0 adds a `language` column (`VARCHAR(10) NOT NULL DEFAULT 'en'`) to the system `users` table. Existing users default to English.

### Features

- **Feature**: System emails and the console UI are now localized per user. Each user has a `language` preference — one of `en`, `fr`, `es`, `de`, `ca`, `pt-BR`, `ja`, `it` — that drives both their console UI locale and the language of the system emails (authentication code, workspace invitation, broadcast circuit-breaker alert) sent to them. The language is changed from the console language switcher and persisted via the new `POST /api/user.updateLanguage` endpoint. Magic-code emails use the recipient's language, circuit-breaker alerts use each owner's language, and workspace invitations use the inviter's language.

## [31.0] - 2026-05-19

### Database Schema Changes

- Migration v31.0 updates the `queue_contact_for_segment_recomputation` trigger function on every workspace database to short-circuit when the inserted `contact_timeline` row is itself a segment membership event (`kind IN ('segment.joined', 'segment.left')`).

### Fixes

- **Fix**: `queue_contact_for_segment_recomputation` trigger no longer re-enqueues contacts when the inserted `contact_timeline` event is itself a segment membership change (`segment.joined`/`segment.left`). Removes a self-loop where every membership write re-queued the same contact.
- **Fix**: Recurring tasks dispatched via HTTP now write `timeout_after` in UTC. The column is `TIMESTAMP WITHOUT TIME ZONE` and the scheduler compares it against `time.Now().UTC()`; on non-UTC hosts the local-time value caused the task to appear "still running" for the host's UTC offset. Same fix applied to the broadcast-pause `next_run_after`.
- **Fix**: `GetWorkspaceConnection`'s pool health check now uses an isolated context for `pool.PingContext` instead of the caller's. A caller-context cancellation no longer triggers pool eviction.

## [30.3] - 2026-05-14

- **Fix**: UTM parameters (`utm_source`, `utm_medium`, `utm_campaign`, `utm_content`, `utm_term`) were dropped from tracked links when click tracking was enabled — the encrypted `/r/` redirect token embedded the raw destination URL instead of the UTM-augmented one. The UTM parameters are now preserved in the redirect target.

## [30.2] - 2026-05-13

- **Fix**: SES `4.4.7 Message expired` (retry-exhaustion) now suppresses on the first event, and any recipient that accumulates 5 consecutive soft bounces with no successful delivery in between is also suppressed; `MessageTooLarge`/`ContentRejected`/`AttachmentRejected` never count (#323).
- **Fix**: Email AI Assistant `setEmailTree` tool now declares `items` on its `children` array schema, so OpenAI-compatible providers no longer reject the request with `array schema missing items` (#324). Anthropic was already lenient about this; only OpenAI-compatible endpoints surfaced the error.
- **Improvement**: `/api/templates.compile` now accepts and returns `subject` and `subject_preview`, rendered through the same Liquid engine used at send time. Previously the API only returned `mjml`/`html`, so the console preview drawer rendered the subject in-browser with `liquidjs`, which could diverge from the Go-side `liquidgo` output used by the send pipeline. Any API consumer can now retrieve the rendered subject directly (#329).
- **Deps**: Bumped `liquidjs` to 10.25.7, `postcss` to 8.5.14, `fast-xml-parser` override to ≥5.8.0 (+ new `fast-xml-builder` ≥1.1.7 override), and `github.com/prometheus/prometheus` to v0.311.3.

## [30.1] - 2026-04-27

- **Security**: Bumped `go.opentelemetry.io/otel` to v1.41.0 in `telemetry/go.mod` (CVE-2026-29181).
- **Deps**: Bumped `gomjml` to v0.12.0.

### Breaking Changes

- **SMTP auth with `SMTP_USE_TLS=false`**: When TLS is explicitly disabled, the SMTP client now uses `PLAIN-NOENC` (go-mail's `SMTPAuthPlainNoEnc`) explicitly instead of `SMTPAuthAutoDiscover`. Previously, go-mail's auto-discover refused `PLAIN`/`LOGIN` over an unencrypted connection (only `SCRAM-SHA-*` and `CRAM-MD5` were tried), and `SMTPAuthPlain` itself also refused unencrypted connections at the AUTH step. `PLAIN-NOENC` bypasses both gates while sending the standard `AUTH PLAIN` command on the wire, so any server that advertises `AUTH PLAIN` (e.g. local maddy/Mailpit relays) accepts it. Operators who have set `SMTP_USE_TLS=false` have already accepted plaintext credential transit, so forcing `PLAIN` aligns with their stated intent. **Action**: none if your relay accepts `PLAIN`. If your relay only accepts `SCRAM`/`CRAM-MD5`, you must enable TLS (`SMTP_USE_TLS=true`) — auto-discover continues to apply when TLS is on.

## [30.0] - 2026-04-23

### Breaking Changes

- **Webhooks**: Signatures now conform to the [Standard Webhooks](https://github.com/standard-webhooks/standard-webhooks/blob/main/spec/standard-webhooks.md) specification and match the published verification code in the docs (#318)
  - Stored secrets are now prefixed with `whsec_` and the 32 random bytes after the prefix are base64-decoded before use as the HMAC key (previously the 44-char base64 string was used directly as raw bytes, making the published Python/JS/Go/PHP verification snippets always fail)
  - V30 migration rotates every existing webhook secret to the new format. Subscriptions, URLs, event filters, enabled state, and delivery history are preserved; only the secret value changes
  - **Consumer action required**: copy the new `whsec_…` secret from the console into your environment and update your verification code to the spec-compliant form shown in the docs. Deliveries that fire during the gap will retry automatically once the consumer's secret is updated

### Data migration

- **Timezone**: `Europe/Kiev` is rewritten to the IANA-canonical `Europe/Kyiv` across `workspaces.settings`, `contacts.timezone`, `segments.timezone`, and `broadcasts.schedule.timezone`. Stored `Europe/Kiev` continued to resolve at runtime via Go's tzdata alias, but the console dropdown (which no longer lists the obsolete name) showed an empty selection for affected rows. The `contacts` triggers are briefly disabled around the rename so it does not emit `contact.updated` webhook events or fill `contact_timeline` with rename entries.

### Other changes

- **Task dispatch no longer swallowed by auth proxies (#320, #317)**: The scheduler's internal `POST /api/tasks.execute` client now refuses to follow redirects (`CheckRedirect = http.ErrUseLastResponse`). Previously, an auth-walling reverse proxy (Cloudflare Access, Authelia, oauth2-proxy, Traefik Forward Auth, etc.) sitting in front of the API could respond with a 302 to its login page; Go's default `http.Client` followed the redirect as a GET, the login page returned 200 OK HTML, and the dispatcher logged "dispatched successfully" while the task never ran. The 302 is now surfaced in the non-200 branch (with the `Location` header logged) so the misconfiguration is loud instead of silent. **Operator note**: if your ingress performs an HTTP→HTTPS redirect on the API path, set `$API_ENDPOINT` to the final HTTPS URL — the dispatch client will no longer silently upgrade it.
- **Task scheduler**: Scheduler tick no longer waits on in-flight HTTP dispatches, so one slow recurring task can't delay dispatch of others on the same tick. Stale tasks left in `running` with an expired `timeout_after` are now reclaimed by `MarkAsRunningTx` on a subsequent tick instead of looping on 409 indefinitely (#317).
- **Task dispatch observability**: The scheduler-side "Task execution request dispatched successfully" log now includes the HTTP `status_code`, and `tasks.execute` logs an entry line on the handler side. Diffing the two streams makes any remaining silent-interception failure mode visible.
- **Feature**: Added AWS region `eu-central-2` (Europe, Zurich) to the S3 provider and integrations region selectors (#316).

## [29.5] - 2026-04-20

- **Feature**: Pause, resume, and cancel broadcasts mid-delivery — even after the orchestrator has finished enqueueing — and cancel is now allowed from the Processing state (#303)
- **Contacts**: Added in-table bulk actions (multi-select delete, add to list, remove from list, unsubscribe) with progress modal and "Skipped" tagging for no-op cases (#299)

## [29.4] - 2026-04-15

- **Feature**: Added `SMTP_BRIDGE_TLS` setting (`off` / `starttls` / `implicit`) to let operators run the SMTP bridge behind a TLS-terminating reverse proxy or in implicit-TLS (SMTPS) mode (#314)
- **Feature**: Blog RSS 2.0 and JSON Feed 1.1 syndication — automatic `/feed.xml` and `/feed.json` endpoints per workspace, per-category feeds, conditional GET with ETag, gzip, XSS-sanitized content, autodiscovery `<link>` tags, and admin-configurable feed settings
- **i18n**: Notification center confirmation banner (subscribe/unsubscribe result) is now translated in all supported languages instead of always showing English (#315)
- **Security**: Bumped transitive `github.com/prometheus/prometheus` from v0.35.0 to v0.311.2 to clear Dependabot alert for CVE-2026-40179 (stored XSS in Prometheus web UI; Notifuse only imports `model/value`, so it was not exploitable)

## [29.3] - 2026-04-12

- **Fix**: Double opt-in confirmation link now correctly transitions contacts from Pending to Active instead of resending the confirmation email in a loop (#313)

## [29.2] - 2026-04-08

- **Feature**: Added OpenAI as LLM provider alongside Anthropic — supports any OpenAI-compatible endpoint (OpenRouter, Ollama, vLLM, LiteLLM, Azure, etc.) via custom base URL, with full streaming and tool use support
- **Security**: Updated liquidjs to 10.25.5 in console and vitest to 3.2.4 in notification center to fix 5 Dependabot vulnerabilities
- **Deps**: Updated @vitejs/plugin-react to 5.2.0 in console and notification center
- **Feature**: Added System Settings drawer for root admin to view and edit system configuration from the dashboard
- **Workspace**: Enforce workspace creation limits via `MAX_WORKSPACES` env var (0 = unlimited), with "upgrade your plan" messaging in the console
- **Improvement**: Email open tracking now works independently of click tracking — added Cache-Control headers to prevent proxy caching, encrypted tracking URLs (`/t/`, `/r/`) to avoid pixel blocker detection, and padded tracking pixel (#307)
- **i18n**: Added Polish language support to the notification center

## [29.1] - 2026-04-07

- **Security**: Upgraded Vite to 7.3.2 in console and notification center to fix arbitrary file read via WebSocket (CVE-2026-39363)
- **Fix**: Removed invalid `visibility` attribute from MJML section output that caused template compilation errors (#305)
- **Fix**: Automation now exits when contact is unsubscribed/bounced/complained for marketing emails, while still allowing transactional emails to be sent (#304)
- **Fix**: Social media buttons now link directly to pages by default instead of wrapping URLs in share prompts; added "Share link" toggle to social element settings (#306)

## [29.0] - 2026-04-04

### Breaking Changes

- **Rename**: "SMTP Relay" renamed to "SMTP Bridge" throughout the application
  - Environment variables: `SMTP_RELAY_*` renamed to `SMTP_BRIDGE_*` (old names still accepted for backward compatibility)
  - Database settings keys migrated automatically via V29 migration
  - JSON API: `smtp_relay_*` fields renamed to `smtp_bridge_*` in setup endpoints
  - Frontend routes: `/settings/smtp-relay` changed to `/settings/smtp-bridge`
  - UI labels: "SMTP Relay" changed to "SMTP Bridge"

- **Workspace**: Enforce team member limits via `MAX_USERS` env var (0 = unlimited), with checks on invite, accept invitation, and direct add — API key users are excluded from the count

- **Security**: Fixed SSRF vulnerability in `/api/detect-favicon` endpoint by adding a safe HTTP client with private IP blocking, DNS rebinding protection, scheme validation, and response size limits
- **Security**: Upgraded happy-dom to 20.8.9 in notification center and picomatch to 4.0.4 in console
- **Improvement**: SMTP EHLO hostname now defaults to the from-email domain instead of the SMTP host, improving compatibility with strict providers (#301)
- **Security**: Updated lodash/lodash-es to 4.18.x, brace-expansion to 5.0.5, and yaml to 2.8.3 to fix prototype pollution, code injection, ReDoS, and stack overflow vulnerabilities

## [28.4] - 2026-03-27

- **Security**: Upgraded picomatch to 4.0.4 in notification center
- **Contacts**: Fixed dropdown menu becoming unresponsive after deleting contacts, and pagination state now persists in URL across page refreshes (#294)
- **Templates**: Test emails now load the full contact record, so Liquid variables like `{{ contact.first_name }}` render correctly

## [28.3] - 2026-03-20

- **Security**: Upgraded google.golang.org/grpc to v1.79.3
- **Security**: Upgraded fast-xml-parser to v5.5.8

## [28.2] - 2026-03-17

- **Postmark**: Added configurable Message Stream support, allowing Postmark to be used for both transactional (`outbound`) and broadcast/marketing emails (#289)
- **Broadcasts**: Fixed MJML code mode templates failing with "template missing content" error when sending broadcasts
- **Contacts**: Fixed `/api/contacts.list` rejecting partial email searches with "invalid email format" error. The `email` filter now accepts partial strings for substring matching as intended (#292)

## [28.1] - 2026-03-09

- **Transactional Emails**: Added `subject_preview` override to `email_options`, allowing dynamic email preheader text per API call with Liquid templating support
- **Templates**: Added language selection to "Send Test Email" modal and "Preview Template" drawer, allowing users to preview and test translated email variants
- **Demo**: Demo workspace now includes French and Spanish translations for all 4 email templates, showcasing the multi-language feature
- **Templates**: Downloaded template files now use the template's name as filename instead of a generic name (#286)
- **Email Builder**: Added `mj-liquid` block type for embedding raw MJML+Liquid code in the visual editor, enabling dynamic structural content like for-loops generating columns or conditional sections
- **Security**: Upgraded liquidjs to 10.25.0

## [28.0] - 2026-03-05

- **Templates**: Added option to choose between visual email builder or MJML code editor when creating templates
- **Templates**: Added ability to translate email templates to languages configured in workspace settings
- **Contacts**: Fixed invalid "Blacklisted" status option in change status dropdown, replaced with valid "Bounced" and "Complained" statuses (#285)
- **SMTP**: Added configurable EHLO hostname for SMTP connections. Some SMTP servers reject `EHLO localhost`; users can now set a custom hostname (e.g., their domain) via the `SMTP_EHLO_HOSTNAME` env var, setup wizard, or workspace integration settings. Defaults to the SMTP host value when empty.
- **Transactional Notifications**: Fixed delivery stats (sent, delivered, failed, bounced) always showing 0 by linking messages to their originating notification via a new `transactional_notification_id` column
- **Email Builder**: Fixed `<mj-attributes>` global styles not applying in preview and sent emails (#282)

## [27.4] - 2026-03-01

- **Notification Center**: Fixed browser language auto-save overwriting contact's manually chosen language. Now only auto-detects when contact has no language set.
- **Email Builder**: Fixed missing MJML component defaults (border-radius, borders, background, direction, textAlign) causing styles not to render in the WYSIWYG editor
- **Transactional Emails**: Added `subject` override to `email_options`, allowing dynamic email subject lines per API call with Liquid templating support (#281)

## [27.3] - 2026-02-28

- **Segments**: Added template filter to email activity conditions, allowing segments like "opened template X at least 3 times"
- **SMTP**: Fixed TLS override option not working for system emails (magic codes, invitations, alerts). The "Use TLS" toggle was ignored, causing certificate errors on local SMTP relays (#275)
- **Automations**: Fixed automation emails rendering `{{ notification_center_url }}` and `{{ unsubscribe_url }}` as empty strings by using the shared template data builder (#279)
- **Segments**: Fixed race condition where background task execution could pick up unrelated tasks, causing flaky segment recompute behavior
- **Security**: Upgraded rollup to 4.59.0 and minimatch to 10.2.4

## [27.2] - 2026-02-21

- **Contacts**: Fixed panic (502) when calling `/api/contacts.list` without the `limit` parameter (#264)
- **Security**: Upgraded fast-xml-parser to 5.3.6
- **Email Builder**: Fixed block toolbar not appearing on divider blocks and improved toolbar positioning
- **Setup**: Strip trailing slash from API endpoint to prevent double-slash URLs breaking sign-in (#266)
- **Email Builder**: Fixed Liquid template variables (e.g. `{{ contact.email }}`) not rendering in preview due to `&nbsp;` entities inserted by Tiptap v3 (#267)
- Update Anthropic Sonnet model from `claude-sonnet-4-5-20250929` to `claude-sonnet-4-6`

## [27.1] - 2026-02-14

- **Automations**: Per-email integration override — choose which email provider sends each email node, for IP warming and load distribution (#257)
- Update Anthropic Opus model from `claude-opus-4-5-20251101` to `claude-opus-4-6`
- **Segments**: Allow `count_value=0` in activity conditions to support "never did X" segments (#249)
- **Security**: Upgraded markdown-it to 14.1.1

## [27.0] - 2026-02-07

### New Features

- **Broadcast Data Feeds**: Added external data feed integration for broadcasts, allowing dynamic content injection from external APIs
  - **Global Feed**: Fetch data once before broadcast starts, available to all recipients via `{{ global_feed.* }}` template variable
  - **Per-Recipient Feed**: Fetch personalized data for each recipient via `{{ recipient_feed.* }}` template variable
  - Custom HTTP headers support for API authentication
  - Automatic retry with circuit breaker protection
  - SSRF protection with URL validation (blocks localhost and private IPs)
  - Real-time feed testing from the broadcast editor

### Database Migration

- Added `data_feed` JSONB column to `broadcasts` table (workspace migration)

### Fixes

- **SMTP M365 OAuth2**: Fixed XOAUTH2 authentication to use sender email instead of fixed auth email, resolving SendAs permission errors and incorrect Sent folder placement (#250)
- **File Manager**: Sanitize uploaded filenames by replacing spaces with dashes and lowercasing extensions (#252)
- **Broadcasts**: Fixed custom endpoint URL not propagating to click tracking and open tracking URLs in sent emails (#254)
- **Email Builder**: Fixed text color/background changes not applying when re-selecting already-styled text in the rich text editor
- **Contacts**: Bulk import now processes contacts in batches of 500, fixing crashes on large imports and improving performance

## [26.15] - 2026-01-31

- **Contacts**: Emails are now normalized to lowercase on import to prevent case-sensitivity issues (#231)
- **Security**: Upgraded fast-xml-parser to 5.3.4

## [26.14] - 2026-01-30

- **Email Builder**: Fixed buttons with HTML content like `<strong>` rendering as default "Button" text instead of custom content (#242, [gomjml PR#33](https://github.com/preslavrachev/gomjml/pull/33))

## [26.13] - 2026-01-25

- **Segments**: Added real-time validation when creating segments to detect duplicate IDs before submission (#243)
- **Email Builder**: Fixed clicking image blocks with links navigating away instead of allowing block selection (#239)
- **Email Builder**: Fixed popover buttons overflowing in certain languages by using auto-width with minimum constraint (#240)
- **Amazon SES**: Fixed Notifuse message ID extraction from webhook

## [26.12] - 2026-01-24

- **Transactional Notifications**: Added card-based UI with delivery stats (sent, delivered, failed, bounced) and period selector (7D/30D/60D)
- **Email Builder**: Fixed clicking links in mj-text blocks navigating away instead of allowing text editing
- **Console i18n**: Added internationalization support with translations for English, French, Spanish, German, Catalan, Brazilian Portuguese, Italian, and Japanese
- **File Manager**: Increased actions column width and simplified new folder modal

## [26.11] - 2026-01-24

- **Broadcasts**: Fixed crash on Broadcasts page when `variations` is null instead of empty array (#233)
- **SMTP Email**: Fixed URL corruption in emails where dots were stripped after quoted-printable line breaks by adding proper SMTP dot-stuffing

## [26.10] - 2026-01-23

- **Automations**: Email node template selector now shows all template categories instead of only marketing templates
- **File Manager**: Added warning modal when selecting images larger than 200KB from email editor to prevent slow email loading times
- **SES Email**: Fixed incorrect quoted-printable encoding in raw emails causing Gmail to break rendering for broadcasts with List-Unsubscribe headers or attachments (#230)
- **Email Builder**: Fixed Raw HTML block content not appearing in preview or sent emails (#229)

## [26.9] - 2026-01-21

- **Contacts**: Fixed CSV import not trimming non-breaking spaces (NBSP) from email addresses and string fields (#223)
- **Email Builder**: Fixed MJML export stripping Liquid template syntax like `{{contact.external_id}}` from links (#225)
- **Email Builder**: Preview now shows `[undefined: varName]` debug message when Liquid variables are missing from template data (#226)

## [26.8] - 2026-01-19

- **File Manager**: Added explicit "Select" button in actions column when opened from email editor, replacing row-click selection behavior
- **File Manager**: Fixed files with spaces in filename breaking image delivery by URL-encoding path segments (#209)
- **Email Builder**: Fixed MJML template import failing when content contains HTML tags like `<br>` or entities like `&nbsp;` (#218)
- **Email Builder**: Fixed link editing in text blocks requiring exact text selection to update URL

## [26.7] - 2026-01-18

- **MJML Engine**: Switched from `mjml-go` to `gomjml` v0.10.0 for MJML-to-HTML compilation
- **File Manager**: Fixed drop zone overlay staying active when dragging files out without dropping
- **Contacts**: Added CSV export with support for current page filters and all contact fields

## [26.6] - 2026-01-18

### Improvements

- **Broadcast Progress UX**: Added progress bar with ETA, clearer status badges, and tooltips to show sending progress (#185)
- **File Manager**: Added single file download, bulk delete, and multi-file ZIP download for selected files (#201)
- **File Manager**: Folder navigation now syncs with browser URL, enabling back/forward navigation and deep linking to folders

## [26.5] - 2026-01-18

### New Features

- Added **SMTP OAuth2 authentication** method with support for Microsoft 365 and Gmail SMTP servers (#184)
- Added **Twilio SendGrid email provider** integration (#178)

### Bug Fixes

- Fix resubcribe to private lists in notification center
- Fix "custom CSS" edit when imported MJML templates have missing default attributes
- Fix email editor switch settings (fullWidth, fluidOnMobile) not persisting after page refresh (#206)

## [26.4] - 2026-01-15

### Bug Fixes

- **Supabase Integration**: Fixed "Before User Created" webhook URL mismatch causing HTTP 405 errors (#198)
- **Email Builder Image Width**: Fixed invalid MJML generated when adding images via the editor. The default `width="100%"` is not valid for mj-image (only px values allowed). Images now default to filling container width when no explicit width is set (#196)

## [26.3] - 2026-01-13

### Bug Fixes

- **Email Builder Column Width**: Fixed columns displaying with zero width in WYSIWYG editor, causing text to wrap character-by-character

## [26.2] - 2026-01-13

### Bug Fixes

- **Email Reply-To Header**: Fixed Reply-To address from email templates not being included in automation and broadcast queue emails (#193)

## [26.1] - 2026-01-13

### Bug Fixes

- **Supabase Integration**: Fixed incorrect JSON field mapping for new email address in email_change webhooks. Changed `email_new` to `new_email` to match Supabase Auth API specification.

## [26.0] - 2026-01-12

### Bug Fixes

- **Automation Email Templating**: Fixed `{{ contact.first_name }}` rendering as `&{John false}` instead of `John` in automation emails. Contact data is now properly converted before passing to the Liquid template engine.
- **List Status Values**: Fixed `add_to_list` automation nodes using invalid `subscribed` status instead of `active`
- **Automation Stats**: Fixed automation stats being reset to 0 when updating automation

### Migration

- **v26**: Automatically fixes `subscribed` → `active` in contact_lists, automation nodes, and timeline entries. Recomputes automation stats from actual data.

## [25.1] - 2026-01-11

### Bug Fixes

- **Automation Terminal Delay Nodes**: Fixed bug where contacts at terminal delay nodes (delay node with no next node) were incorrectly marked as "completed" instead of staying "active" while waiting for the delay to expire
  - Contacts now correctly wait at terminal delay nodes until scheduled time, then complete

### Testing Improvements

- Fixed invalid delay node configurations in automation e2e tests (invalid unit "seconds" and duration 0)
- Added `waitForStatsCompleted()` helper for polling-based stats verification to fix test flakiness
- Improved test stability for automation scheduler timing edge cases

## [24.0] - 2026-01-10

### Bug Fixes

- **Automation Enrollment Failure**: Fixed "cannot set path in scalar" error when enrolling contacts in automations where the `stats` field contained a JSONB scalar value instead of an object
  - Migration v24 fixes existing automations by setting `stats = '{}'` where `jsonb_typeof(stats) != 'object'`

## [23.0] - 2026-01-09

### Bug Fixes

- **Automation Triggers Not Firing**: Fixed critical bug where automations with "List / Subscribed" trigger never fired for workspaces created after v18 (#190)
  - Root cause: `init.go` had outdated trigger functions producing generic event kinds (`insert_contact_list`) instead of semantic event kinds (`list.subscribed`)
  - New workspaces only got `InitializeWorkspaceDatabase()` without running migrations, so they never received the v18 trigger updates
  - V23 migration reinstalls correct trigger functions on ALL existing workspaces
  - Updated `init.go` to use semantic event kinds for new workspaces
  - Fixed e2e test that was masking the bug by manually inserting timeline events

### Database Schema Changes

- Migration v23.0 reinstalls three PostgreSQL trigger functions with semantic event naming:
  - `track_contact_list_changes()`: `insert_contact_list` → `list.subscribed`, `list.confirmed`, etc.
  - `track_contact_segment_changes()`: `join_segment` → `segment.joined`, `leave_segment` → `segment.left`
  - `track_contact_changes()`: `insert_contact` → `contact.created`, `update_contact` → `contact.updated`

## [22.6] - 2026-01-06

### Bug Fixes

- **SMTP Multi-line Banner**: Fixed SMTP connections failing with "EHLO rejected with code: 220" error when server sends multi-line 220 greeting banner (RFC 5321 compliant fix for #183)

## [22.5] - 2026-01-06

### Bug Fixes

- **Segment Date Filters**: Fixed date picker sending dates in wrong format (`YYYY-MM-DD HH:mm:ss` instead of ISO8601). Frontend now sends proper RFC3339 format for all segment date filters including contact fields, timeline timeframes, and custom events goal timeframes (fixes #182)

## [22.4] - 2026-01-06

### Bug Fixes

- **Broadcast Emails**: Fixed regression from v21.0 email queue system where system template variables (`{{ unsubscribe_url }}`, `{{ notification_center_url }}`, `{{ broadcast.name }}`, etc.) were not rendering in broadcast emails (fixes #180)
- **Message History**: Fixed regression where template data was empty in message history for queue-based sends

## [22.3] - 2026-01-06

### Bug Fixes

- **Automation Flow Editor**: Fixed stale closure bug causing nodes to disappear when adding children to ListStatusBranch handles (fixes #179)

## [22.2] - 2025-12-31

### Features

- **Programmatic Root Authentication**: New `/api/user.rootSignin` endpoint for CI/CD and automation
  - HMAC-SHA256 signature authentication using existing `SECRET_KEY`
  - 60-second timestamp window to prevent replay attacks
  - Rate limited (5 attempts per 5 minutes)

## [22.1] - 2025-12-29

### Features

- **Email AI Assistant**: AI-powered design assistant for email templates
  - Streaming chat with Anthropic Claude models
  - Tool use for modifying email structure, blocks, and content
  - Server-side web scraping and search for content inspiration
  - Auto-expand tree to selected block for better navigation

### Improvements

- **AI Assistant UX**: Both Email and Blog AI assistants now show a helpful setup prompt when the Anthropic integration is not configured, guiding users to the integration settings
- **Unified AI Assistant codebase**: Refactored Email and Blog AI assistants to share common code, reducing duplication by ~60% and ensuring consistent behavior
- **Consistent AI Assistant styling**: Both assistants now use the same color scheme for a unified experience

## [22.0] - 2025-12-28

### Features

- **Blog AI Assistant**: AI-powered writing assistant for blog posts

  - Streaming chat with Anthropic Claude models (Opus, Sonnet, Haiku)
  - Tool use for updating blog content and metadata directly in editor
  - Server-side web scraping and search via Firecrawl integration
  - Session cost tracking with input/output token breakdown

- **LLM Integration**: Anthropic API support with encrypted API key storage
- **Firecrawl Integration**: Web scraping (`scrape_url`) and search (`search_web`) tools

## [21.0] - 2025-12-23

### Database Schema Changes

- Migration v21.0 introduces the email queue system:
  - `email_queue` table for unified broadcast and automation email delivery
  - Added `enqueued_count` column to `broadcasts` table
  - Migrated broadcast statuses: `sending` → `processing`, `sent` → `processed`

### Features

- **Email Queue System**: Centralized queue for all outbound marketing emails

  - Unified delivery for broadcasts and automations
  - Priority-based processing with retry logic
  - Per-integration rate limiting
  - Background worker with graceful shutdown

- **Automation Performance**: Single-tick execution optimization

  - Process multiple nodes per scheduler tick until delay or completion
  - 10-node safety limit per tick prevents runaway loops
  - State persisted after each node for crash recovery

- **Automation Timeline Events**: Track contact journey lifecycle
  - `automation.start` event on enrollment
  - `automation.end` event on completion/exit/failure

### Breaking Changes

- Broadcast statuses renamed: `sending` → `processing`, `sent` → `processed`

## [20.0] - 2025-12-21

### Database Schema Changes

- Migration v20.0 introduces the automations system with 4 new workspace tables:
  - `automations` - Workflow definitions with trigger config, nodes, and statistics
  - `contact_automations` - Tracks each contact's journey through automations
  - `automation_node_executions` - Audit log of node executions for debugging
  - `automation_trigger_log` - Trigger event logging

### Features

- **Marketing Automations**: Visual workflow builder for automated contact journeys

  - Event-driven triggers from contact timeline (contact, list, segment, email, custom events)
  - Trigger frequency control: `once` (first occurrence) or `every_time`
  - Conditional triggers using segment filter conditions
  - Field-specific triggers for contact updates (e.g., trigger only when `custom_string_1` changes)

- **Automation Node Types**:

  - **Trigger**: Entry point based on timeline events with configurable conditions
  - **Delay**: Pause workflow for minutes, hours, or days
  - **Email**: Send templated emails using workspace email provider with tracking
  - **Branch**: Conditional branching with multiple paths based on segment conditions
  - **Filter**: Pass/fail routing based on contact attributes
  - **Add to List**: Subscribe contacts to additional lists
  - **Remove from List**: Unsubscribe contacts from lists
  - **A/B Test**: Deterministic variant selection using FNV-32a hashing for consistent splits
  - **Webhook**: POST contact data to external URLs with authorization headers

- **Visual Flow Editor**: Drag-and-drop canvas for designing automation workflows

  - Node positioning with visual connections
  - Type-specific configuration panels
  - Real-time validation

- **Automation Lifecycle Management**:

  - Draft mode for building and testing
  - Activate to go live (creates PostgreSQL triggers)
  - Pause to stop new enrollments while preserving in-progress journeys
  - Soft-delete with recovery capability

- **Contact Journey Tracking**:

  - Full audit trail of node executions with timestamps and duration
  - Contact status tracking (active, completed, exited, failed)
  - Exit reasons for debugging
  - Node execution output logging

- **Execution Engine**:

  - Background scheduler polling every 10 seconds
  - Batch processing (50 contacts per batch)
  - Round-robin workload distribution across workspaces
  - Retry logic with exponential backoff (max 5 retries)
  - Graceful shutdown handling

- **Statistics Dashboard**:

  - Enrolled contacts count
  - Completed journeys
  - Exited contacts (with reasons)
  - Failed executions

- **API Endpoints** (`/api/automations.*`):
  - `create`, `get`, `list`, `update`, `delete`
  - `activate`, `pause` for lifecycle management
  - `nodeExecutions` for contact journey audit trail

## [19.6] - 2025-12-19

- Fix: SMTP integration now works with strict SMTP servers (#172)
  - Replaced go-mail SMTP client with raw SMTP command implementation
  - MAIL FROM command no longer includes BODY=8BITMIME or SMTPUTF8 extensions that caused "501 5.5.4 Syntax error in parameters" errors
  - Message composition (MIME, headers, attachments) still handled by go-mail

## [19.5] - 2025-12-16

- Fix: Task completion now saves final state to prevent stale progress display in UI (#157)
- Fix: Prevent concurrent task execution race condition that could cause duplicate broadcast emails
- Fix: Unsubscribes via notification center link are now tracked in broadcast statistics (#165)
- Fix: Email builder now respects column width attributes in section blocks
- Fix: Contact bulk import now handles duplicate emails in a single batch (#167)
- Fix: Image alt text now supports Liquid template variables (#168)

## [19.4] - 2025-12-12

- Fix: Broadcast recipient count mismatch - `CountContactsForBroadcast` now filters soft-deleted lists consistently with `GetContactsForBroadcast`
- Fix: Contact list pagination now uses nanosecond precision timestamps to prevent skipping contacts created within the same second (#159)
- Fix: Broadcast delivery now uses deterministic ordering (`created_at ASC, email ASC`) to prevent skipping contacts with identical timestamps during bulk imports (#157)
- Enhancement: SES configuration set is now optional for transactional emails
- Fix: `mailto:` links are no longer tracked (prevents broken email client links)

## [19.3] - 2025-12-09

- Fix SES non-ASCII characters in email local part (e.g., `Añejandramendo@gmail.com`) now encoded with RFC 2047

## [19.2] - 2025-12-04

- fix update contact form
- fix non-ASCII characters in SES
- fix team table overflow when email is too long (#149)
- add TLS switch to setup wizard SMTP settings

## [19.1] - 2025-12-02

- Enhancement: Added `full_name` field to the Add Contact drawer

## [19.0] - 2025-12-01

### Features

- **Outgoing Webhooks**: Subscribe to workspace events and receive HTTP notifications
  - CRUD API for webhook subscriptions (`/api/webhookSubscriptions.*`)
  - Event types: `contact.*`, `email.*`, `list.*`, `segment.*`, `custom_event.*`
  - HMAC-SHA256 signature verification (Standard Webhooks spec)
  - Automatic retries with exponential backoff (up to 10 attempts over 24h)
  - Custom event filters for fine-grained subscription control
  - Test webhook endpoint for integration debugging
  - Delivery logs with 7-day retention
- **Contact `full_name` field**: Native field for systems without separate first/last names

### Bug Fixes

- Fixed timeline timestamps showing incorrect times (now uses `CURRENT_TIMESTAMP` in triggers)
- Fixed JSON field filters with number/time values failing validation (#140)
- Fixed contact scan error on migrated databases due to column ordering mismatch (replaced `SELECT *` with explicit column list)

### Breaking Changes

- Renamed `webhook_events` table to `inbound_webhook_events` to distinguish from outgoing webhooks

## [18.3] - 2025-11-30

- Fix: SEO settings not being persisted when creating a new blog post
- Enhancement: Featured image thumbnail now displays in the Title column with a popover for full-size preview in the blog posts list

## [18.2] - 2025-11-29

### Changes

- **API Endpoints**: Renamed custom events endpoints from singular to plural for consistency
  - `POST /api/customEvent.upsert` → `POST /api/customEvents.upsert`
  - `POST /api/customEvent.import` → `POST /api/customEvents.import`
  - `GET /api/customEvent.get` → `GET /api/customEvents.get`
  - `GET /api/customEvent.list` → `GET /api/customEvents.list`

## [18.1] - 2025-11-29

### Enhancements

- **File Manager**: Added support for modern image formats (WebP, AVIF, JPEG XL)
  - `.webp` files now display with proper image previews
  - `.avif` files now display with proper image previews
  - `.jxl` (JPEG XL) files now display with proper image previews

## [18.0] - 2025-11-29

### Database Schema Changes

- Migration v18.0 introduces custom events tracking system
- Removed deprecated contact fields: `lifetime_value`, `orders_count`, `last_order_at`
- Renamed contact timeline event kinds to semantic dotted format:
  - Contact: `insert_contact` → `contact.created`, `update_contact` → `contact.updated`
  - Lists: `insert_contact_list` → `list.subscribed`/`list.pending`, status changes → `list.confirmed`/`list.resubscribed`/`list.unsubscribed`/`list.bounced`/`list.complained`
  - Segments: `join_segment` → `segment.joined`, `leave_segment` → `segment.left`
- Added `custom_events` table for tracking user behavior and goals
- Added computed fields in segmentation engine for custom events goal aggregations

### Features

- **Custom Events API**: Track user behavior and conversion goals

  - `POST /api/customEvents.upsert` - Create or update a single event
  - `POST /api/customEvents.import` - Batch import up to 50 events
  - `GET /api/customEvents.get` - Retrieve event by workspace, event name, and external ID
  - `GET /api/customEvents.list` - List events by email or event name
  - Goal tracking with types: `purchase`, `subscription`, `lead`, `signup`, `booking`, `trial`, `other`
  - Soft-delete support via `deleted_at` field

- **Segmentation with Custom Events Goals**: Build segments based on goal aggregations
  ```json
  {
    "source": "custom_events_goals",
    "custom_events_goal": {
      "goal_type": "purchase",
      "aggregate_operator": "sum",
      "operator": "gte",
      "value": 500,
      "timeframe_operator": "in_the_last_days",
      "timeframe_values": ["30"]
    }
  }
  ```
  - Aggregate operators: `sum`, `count`, `avg`, `min`, `max`
  - Timeframe operators: `anytime`, `in_the_last_days`, `in_date_range`, `before_date`, `after_date`

### Breaking Changes

- Removed `lifetime_value`, `orders_count`, `last_order_at` from Contact model
- Segments using deprecated contact fields will be deleted during migration
- Contact timeline event kinds renamed (existing data migrated automatically)
- Segment tree `TreeNodeLeaf.table` field renamed to `source` (existing segments migrated automatically)

## [17.4] - 2025-11-28

- Enhancement: The File Manager now supports S3-compatible storage providers with path-style bucket endpoint.

## [17.3] - 2025-11-27

- New feature: Blog posts can now be scheduled for publication at past or future dates, allowing you to plan posts in advance or import posts with their original publication dates.

## [17.2] - 2025-11-27

- Fix: retrieve broadcasts list when `pause_reason` or `winning_template` is null to avoid SQL errors
- Fix: blog cache is cleared when updating mailing lists to ensure subscription forms work correctly
- Enahncement: blog theme shows a helpful error message when no public lists are configured for newsletter subscription forms

## [17.1] - 2025-11-27

- Fix: Invitation links now correctly point to `/console/accept-invitation` instead of `/accept-invitation` to match the new console path

## [17.0] - 2025-11-26

### Database Schema Changes

- Migration v17.0 introduces blog feature support

### Features

- **Blog Feature**: Full-featured blogging system with advanced templating capabilities

  - Notion-like blog post editor for intuitive content creation
  - Full control over templating using Liquid syntax for dynamic content
  - The blog is served at the root path `/` of the custom domain configured in the workspace settings when it's enabled

- **Segmentation Engine JSON Support**: Enhanced contact segmentation with JSON attribute matching
  - Support for matching contact `custom_json_x` attributes in segmentation rules
  - Advanced filtering capabilities for complex contact data structures
  - Improved targeting precision for email campaigns and contact management

### Enhancements

- **Template Permission Updates**: Custom email blocks now use template write permissions instead of workspace write permissions for better security granularity
- **Auto-unsubscribe Enhancement**: Notification center now automatically processes unsubscribe actions when the unsubscribe link loads, improving user experience

### Breaking Changes

- The console UI is now serverd at `/console` instead of `/` to avoid conflicts with the new blog feature. When the blog is disabled the `/` path will redirect to `/console`.
- Permission system updated: saving custom email blocks requires `templates:write` permission instead of `workspace:write`

## [16.3] - 2025-11-15

### Fixes

- Fix: Replace hardcoded SMTP PLAIN auth with auto-discover to support Azure Communication Email and other providers requiring LOGIN authentication

## [16.2] - 2025-11-14

### Fixes

- Fix: Setup wizard redirection loop when API_ENDPOINT differs from actual console host name
- Add `/healthz` endpoint for container health checks that pings the database

## [16.1] - 2025-11-06

### Features

- **SMTP Relay for Transactional Emails**: Built-in SMTP relay server for sending transactional emails via standard SMTP clients
  - Send transactional emails using SMTP protocol instead of HTTP API calls
  - Useful for integrating legacy systems and standard email libraries
  - TLS encryption support on port 587 with STARTTLS
  - Authentication using workspace API credentials
  - Email body contains JSON payload matching Transactional API format
  - Configuration via environment variables: `SMTP_RELAY_ENABLED`, `SMTP_RELAY_PORT`, `SMTP_RELAY_DOMAIN`, `SMTP_RELAY_TLS_CERT_BASE64`, `SMTP_RELAY_TLS_KEY_BASE64`

## [16.0] - 2025-11-03

### Database Schema Changes

- Added `integration_id` column to `transactional_notifications` and `templates` tables for integration-managed resources

### Security

- **Message Data Encryption**: Template data variables are now encrypted at rest in the database
  - Message history `message_data.data` field is encrypted using AES-256-GCM with workspace secret key
  - Only new messages are encrypted (no migration of existing data)
  - Automatic encryption on message creation and decryption on retrieval
  - Backward compatible: unencrypted messages from before this version can still be read
  - Metadata remains unencrypted for query performance
  - Protects sensitive data like tokens, API keys, and personal information in template variables

### Features

- **Supabase Integration**: Connect Supabase Auth with Notifuse
  - Auth Email Hook: Send branded authentication emails (signup, magic link, password recovery, email change, reauthentication)
  - Before User Created Hook: Automatically sync new Supabase users to Notifuse contacts
  - Auto-generated email templates for all Supabase auth events with proper Liquid variables
  - HMAC-SHA256 webhook signature verification for security
  - Optional automatic list subscription and disposable email rejection
  - Field mapping: Supabase `user_metadata` to configurable Notifuse custom JSON field
- Integration-managed templates and transactional notifications cannot be deleted (but can be edited)

## [15.0] - 2025-11-01

### 🔒 SECURITY UPGRADE: PASETO → JWT + Enhanced Authentication Security

This is a **major security release** that migrates the authentication system from PASETO to JWT (HS256) and implements comprehensive security improvements.

### ⚠️ BREAKING CHANGES

**Migration Requirements:**

- **REQUIRED**: Set `SECRET_KEY` environment variable before upgrading
  - **CRITICAL FOR EXISTING DEPLOYMENTS**:
    - If you already have `SECRET_KEY` set: **Keep it unchanged** (do not generate a new one)
    - If migrating from PASETO: Use your existing PASETO key: `export SECRET_KEY="$PASETO_PRIVATE_KEY"`
  - **For new installations only**: Generate new key: `export SECRET_KEY=$(openssl rand -base64 32)`
- Server will automatically restart after migration to reload JWT configuration

**🚨 CRITICAL WARNING**:

- **DO NOT change your existing SECRET_KEY** - it encrypts all workspace integration secrets (email provider API keys, SMTP passwords, etc.)
- Changing SECRET_KEY will:
  - ❌ Make all encrypted integration secrets unreadable (permanent data loss)
  - ❌ Break all email sending (SparkPost, Mailjet, Mailgun, SMTP credentials lost)
  - ❌ Invalidate all JWT tokens and user sessions
- **Only generate a new SECRET_KEY for fresh installations with no existing data**

**What Gets Invalidated (During PASETO → JWT Migration):**

- ✗ All user sessions (users must log in again - PASETO tokens → JWT tokens)
- ✗ All API keys (must be regenerated - PASETO format → JWT format)
- ✗ All pending workspace invitations (invitation tokens were PASETO-signed)
- ✗ All active magic codes (migrating from plain-text → HMAC-SHA256 hashes)

**Why:** PASETO tokens are incompatible with JWT verification. Clean migration ensures no security gaps.

**Important Notes:**

- If you're already using JWT (not migrating from PASETO), and you keep your existing `SECRET_KEY`, your existing sessions remain valid.
- The `SECRET_KEY` is also used to encrypt workspace integration secrets (API keys, SMTP credentials). **Never change it on existing deployments** or you'll lose access to all encrypted credentials permanently.

### Security Improvements

#### 1. **JWT Authentication (HS256)**

- Migrated from PASETO to industry-standard JWT with HMAC-SHA256 signing
- **Simplified setup**: Uses symmetric key (`SECRET_KEY`) instead of PASETO's asymmetric key pair
  - No need to generate and manage separate public/private keys
  - Single `SECRET_KEY` environment variable for all cryptographic operations
  - Easier deployment and configuration management
- Algorithm confusion attack prevention (strict HMAC validation)
- Comprehensive token validation (signature, expiration, claims)
- Compatible with standard JWT libraries and tools

#### 2. **HMAC-Protected Magic Codes**

- Magic codes now stored as HMAC-SHA256 hashes (no plain text in database)
- Database compromise cannot reveal authentication codes
- Constant-time comparison prevents timing attacks
- Migration clears all existing plain-text codes

#### 3. **Server-Side Logout**

- New `/api/user.logout` endpoint (POST, requires authentication)
- Deletes ALL sessions for the authenticated user from database
- Tokens become immediately invalid after logout
- Protected endpoints now verify session exists in database
- Returns 401 Unauthorized if session has been deleted
- Frontend integration with graceful error handling

#### 4. **Rate Limiting for Authentication Endpoints**

- Protection against brute force attacks and email bombing
- In-memory rate limiter with sliding window algorithm
- Sign-in endpoint: 5 attempts per 5 minutes per email address
- Verify code endpoint: 5 attempts per 5 minutes per email address
- Rate limiter automatically resets on successful authentication
- Thread-safe concurrent access with automatic cleanup
- Independent rate limits per user and per endpoint
- Prevents magic code brute force attacks (blocks 99%+ of attempts)

### Features

- Enhanced session verification in `GetCurrentUser` endpoint
- Added `DeleteAllSessionsByUserID` method to user repository
- Added `Logout` method to user service interface
- Frontend `AuthContext` now calls backend logout before clearing local storage
- Migration automatically cleans up incompatible authentication artifacts

### Testing

- New integration tests for logout functionality (`tests/integration/user_logout_test.go`)
- New integration tests for rate limiter (`tests/integration/rate_limiter_test.go`)
- Unit tests for rate limiter with race detection
- Fixed race condition in concurrent rate limiter test (atomic operations)
- All tests pass with `-race` flag enabled

### Documentation

- Updated security audit document (`SECURITY_AUDIT_JWT_SESSIONS.md`)
- Changed "No Server-Side Logout" from 🔴 CRITICAL to ✅ IMPLEMENTED
- Changed "Brute Force Risk" from MEDIUM to LOW
- Added detailed implementation notes and testing coverage
- Comprehensive migration guide in v15 migration file

### Post-Migration Actions Required

1. **Users**: Log in again with email/password (or magic code)
2. **API Key Holders**: Regenerate API keys in Settings → API Keys
3. **Integrations**: Update all API integrations with new keys
4. **Workspace Admins**: Resend pending invitations via Settings → Members → Invitations

### Migration Notes

- Migration v15 is idempotent and safe to run multiple times
- Estimated migration time: < 1 second
- Server automatically restarts after migration
- Migration validates `SECRET_KEY` environment variable before proceeding
- Comprehensive migration summary displayed in console

## [14.1] - 2025-11-01

### Features

- **Bulk Contact Import**: New `/api/contacts.import` endpoint for efficiently importing large numbers of contacts
  - Creates or updates multiple contacts in a single batch operation using PostgreSQL bulk upsert
  - Returns individual operation results (created/updated/error) for each contact
  - Optional bulk subscription to lists via `subscribe_to_lists` parameter
  - Significantly faster than individual upsert operations for large imports
  - Batch size of 100 contacts processed at a time in the UI
  - Supports partial success - some contacts can succeed while others fail validation

## [14.0] - 2025-10-31

### Database Schema Changes

- Added `channel_options` JSONB column to `message_history` table to store email/SMS/push delivery options (CC, BCC, FromName, ReplyTo...)

### Features

- **Internal Task Scheduler**: Tasks now execute automatically every 30 seconds
  - No external cron job required
  - Configurable via `TASK_SCHEDULER_ENABLED`, `TASK_SCHEDULER_INTERVAL`, `TASK_SCHEDULER_MAX_TASKS`
  - Starts automatically with the app, stops gracefully on shutdown
  - Faster task processing (30s vs 60s minimum with external cron)
- **Privacy Settings**: New optional configuration for telemetry and update checks
  - `TELEMETRY` environment variable (optional) - Send anonymous usage statistics
  - `CHECK_FOR_UPDATES` environment variable (optional) - Check for new versions
  - Both can be configured via setup wizard if not set as environment variables
  - For existing installations: migration v14 sets both to `true` by default (respects env vars if set)
  - Environment variables always take precedence over database settings
- Message history now stores email delivery options:
  - CC (carbon copy recipients)
  - BCC (blind carbon copy recipients)
  - FromName (sender display name override)
  - ReplyTo (reply-to address override)
- Message preview drawer displays email delivery options when present
- Only stores email options in this version (SMS/push to be added later)
- Modernized Docker Compose to use current standards: renamed `docker-compose.yml` to `compose.yaml`, removed deprecated `version` field, updated commands to use `docker compose` plugin syntax, and improved `.env` file integration

### UI Changes

- Removed cron setup instructions from setup wizard
- Removed cron status warning banner from workspace layout
- Simpler onboarding experience - no manual cron configuration needed
- Added preview mode to notification center
- **Setup Wizard Improvements**:
  - Added newsletter subscription option
  - PASETO keys configuration moved to collapsible "Advanced Settings" section
  - Added "Privacy Settings" section for telemetry and update check configuration
  - Improved restart handling: displays setup completion screen immediately while server restarts
  - User can review generated keys before manually redirecting to signin

### Deprecated (kept for backward compatibility)

- `/api/cron` HTTP endpoint (internal scheduler is now primary)
- `/api/cron.status` HTTP endpoint (still functional but not advertised)

### Fixes

- Fix: SMTP now supports unauthenticated/anonymous connections (e.g., local mail relays on port 25)
- Fix: Docker images now built with CGO disabled to prevent SIGILL crashes on older CPUs
- Fix: Decode HTML entities in URL attributes to ensure links with query parameters work correctly in MJML-compiled emails
- Fix: Normalize browser timezone names to canonical IANA format to prevent timezone mismatch errors
- Fix: Broadcast pause also pauses the associated task

### Migration Notes

- Added `ShouldRestartServer()` method to migration interface
- Migrations can now trigger automatic server restart when config reload is needed
- Existing messages will have `channel_options = NULL` (no backfill)
- Migration v14 adds default telemetry and update check settings for existing installations (both default to `true`)
- Migration is idempotent and safe to run multiple times
- Estimated migration time: < 1 second per workspace
- Server will automatically restart after migration to reload all configuration settings

## [13.7] - 2025-10-25

- New feature: transactional email API now supports `from_name` parameter to override the default sender name

## [13.6] - 2025-10-24

- Upgrade github.com/wneessen/go-mail from v0.7.1 to v0.7.2

## [13.5] - 2025-10-23

- Fix: SMTP transport now supports multiple CC and BCC recipients

## [13.4] - 2025-10-22

- Fix: segment filters now support multiple values for contains/not_contains operators
- Multiple values are combined with OR logic as indicated in the UI

## [13.3] - 2025-10-11

- Fix: custom field labels now display consistently in contacts table column headers and JSON viewer popups
- Contacts table columns now use custom field labels from workspace settings instead of generic defaults
- JSON custom fields now show custom labels in their popover titles

## [13.2] - 2025-10-10

- Add new filters to message history: filter by message ID, external ID, and list ID
- List ID filter supports searching messages sent to a specific list
- New feature: customize display names for contact custom fields in workspace settings

## [13.1] - 2025-10-09

- Fix SMTP form default `use_tls` not being included in form submissions

## [13.0] - 2025-10-09

- New feature: segmentation engine now supports relative dates (e.g., "in the last 30 days")
- Segments containing relative dates are automatically refreshed every day at 5am in the segment timezone
- Fix critical regression introduced in v11 that blocked broadcast sending

## [12.0] - 2025-10-08

- Move rate limit configuration from broadcast audience settings to email integration settings
- Rate limit is now a required field on email integrations (default: 25 emails/minute)
- Simplifies broadcast configuration and centralizes rate limiting at the integration level
- Migration v12 automatically sets default rate limit on all existing email integrations

## [11.0] - 2025-10-08

- New feature: setup wizard for initial configuration
- Many environment variables are now optional and can be configured through the setup wizard: `ROOT_EMAIL`, `API_ENDPOINT`, `PASETO_PRIVATE_KEY`, `PASETO_PUBLIC_KEY`, `SMTP_HOST`, `SMTP_PORT`, `SMTP_USERNAME`, `SMTP_PASSWORD`, `SMTP_FROM_EMAIL`, `SMTP_FROM_NAME`
- Database environment variables remain required: `DB_HOST`, `DB_PORT`, `DB_USER`, `DB_PASSWORD`
- `SECRET_KEY` remains required (or `PASETO_PRIVATE_KEY` as backward compatibility fallback) to encrypt sensitive data in the database
- Configuration can be provided through setup wizard on first install and stored securely in database
- PASETO keys can be generated automatically and shown at the end of the setup wizard
- Environment variables always override database settings when present

## [10.0] - 2025-10-07

- New feature: automatic contact list status updates on bounce and complaint events
- Add `list_ids` TEXT[] column to `message_history` table to track which lists a message was sent to
- Add database trigger to automatically update `contact_lists` status to 'bounced' or 'complained' when hard bounces or complaints occur
- Distinguish between hard bounces (permanent failures) and soft bounces (temporary failures) - only hard bounces affect contact status
- Status hierarchy: complained > bounced > other statuses
- Backfill historical broadcast messages with list associations
- Render broadcast name in message logs
- escape special characters in MJML import/export

## [9.0] - 2025-10-06

- New feature: email attachments support for transactional emails
- Add `message_attachments` table for deduplication and storage of attachment content
- Add `attachments` JSONB column to `message_history` table
- Support for attachments across all ESP integrations (SMTP, SES, SparkPost, Postmark, Mailgun, Mailjet)
- Maximum 20 attachments per email, 3MB per file, 10MB total

## [8.0] - 2025-10-04

- New feature: real-time contact segmentation engine
- Add `db_created_at` and `db_updated_at` fields to contacts table for accurate database tracking
- Add `kind` field to contact timeline for granular event types (e.g., open_email, click_email)
- Make `created_at` and `updated_at` optional with database defaults to support historical data imports
- Ensure all timestamps stored in UTC timezone

## [7.1] - 2025-10-04

- Fix panic when broadcast rate limit is set to less than 60 emails per minute
- Improve rate limiting calculation to properly handle low rate limits

## [7.0] - 2025-10-02

- New feature: contact events timeline (messages, webhook events, profile mutations etc...). It's the backbone of the upcoming automations feature.

## [6.11] - 2025-09-30

- Implement per-broadcast rate limiting functionality
- Add support for broadcast-specific rate limits that override system defaults
- Make rate limit field required in broadcast form with default value of 25 emails/minute
- Add comprehensive test coverage for per-broadcast rate limiting

## [6.10] - 2025-09-29

- Upgrade github.com/wneessen/go-mail from v0.6.2 to v0.7.1

## [6.9] - 2025-09-28

- Add cron status monitoring endpoint `/api/cron.status`
- Add SettingRepository for managing application settings
- Add automatic cron health checking in frontend console
- Add visual banner with setup instructions when cron is not running
- Update TaskService to track last cron execution timestamp

## [6.8] - 2025-09-24

- Fix scheduled broadcast time handling to use string format instead of time.Time
- Remove broadcast service dependency from task service tests
- Update ParseScheduledDateTime tests to match implementation behavior

## [6.7] - 2025-09-19

- Add new workspace dashboard

## [6.6] - 2025-09-12

- Bulk update contacts functionality to console

## [6.5] - 2025-09-10

- Add delete contact functionality to console
- Redact email addresses in message history and webhook events when deleting a contact

## [6.4] - 2025-09-10

- Add test email functionality to broadcast variations
- Fix permissions for test emails to require read template and write contact permissions

## [6.3] - 2025-09-08

- Fix set permissions on root user
- Force all permissions to owners

## [6.2] - 2025-09-08

- Fix circuit breaker error message in broadcast pause reason
- Simplify broadcast circuit breaker notification email

## [6.1] - 2025-09-07

- hide menu items in console when user doesn't have access to the resource
- disabled create/update buttons in console when user doesn't have write permissions

## [6.0] - 2025-09-07

- Add permissions with roles per workspace

## [5.0] - 2025-09-06

- Add pause_reason column to the broadcasts table to store the reason for broadcast pause
- Pause broadcasts when circuit breaker is triggered
- Add system notification service to email circuit breaker events

## [4.0] - 2025-09-06

- Add migrations to the system and workspace databases
- Add permissions column to the user_workspaces table for future permission management
- Add UI previsions about broadcast rate limit per hour/day

## [3.14] - 2025-09-05

- Fix VARCHAR(255) constraint for status_info in message_history table

## [3.13] - 2025-09-03

- Fix z-index for file manager in template editor
- Improve broadcast UI with remaining test time, refresh button, and variations stats
- Improve transactional email API command modal with more examples and better documentation

## [3.12] - 2025-09-02

### Security

- Only root user can create new workspaces
- Added server-side validation to restrict workspace creation to the user specified in `ROOT_EMAIL` environment variable
- Create workspace UI elements are now hidden for non-root users in the console interface

## [v3.11] - 2025-09-01

### Fixed

- Hide deleted list in notification center when user has subscribed

## [v3.10] - 2025-09-01

### Added

- View a resend member invitations
- Access template test data in "Send test template" transactional email

## [v3.9] - 2025-08-31

### Added

- Mailgun integration now supports broadcast campaigns and newsletters, in addition to transactional emails

## [v3.8] - 2025-08-30

### Fixed

- Fixed issue: accept invitation

## [v3.7] - 2025-08-28

### Added

- New feature: custom endpoint URL in workspace settings to customize the tracking links and notification center URLs

## [v3.6] - 2025-08-28

### Fixed

- MJML raw-block is now editable

## [v3.5] - 2025-08-28

### Changed

- Dates format is only English

## [v3.4] - 2025-08-27

### Changed

- Anonymous users can't signin anymore, they need to be invited to a workspace

## [v3.3] - 2025-08-27

### Deprecated

- The SECRET_KEY env var is now deprecated, and uses the PASETO_PRIVATE_KEY value to simplify deployments

## [v3.2] - 2025-08-27

### Added

- Install Notifuse quickly for non-production workload using a Docker compose that embeds Postgres

## [v3.1] - 2025-08-25

### Added

- Launch of the new Notifuse V3
