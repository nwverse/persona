# Choose a feed URL or an RSSHub route

If the publisher already offers RSS, Atom or JSON Feed, use that feed's URL directly.
Choose an RSSHub route for a site that needs RSSHub to produce the feed.
The configured instance address applies to routes.

If updates arrive too slowly, check `refresh_minutes`. Increase the interval if the
source reports too many requests. The response format controls how
Persona reads the feed. The refresh interval stays the same.

[Subscription settings](../../extensions/rsshub/persona-extension.json)
