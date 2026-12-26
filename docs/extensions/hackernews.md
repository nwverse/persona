# Find a post hidden by filters

Hacker News checks keywords against the story title and domain. A term that appears
only in the article body will not match. Matching ignores capitalization.

If you set several keywords, any one can qualify a story. An excluded keyword still
hides it, and the story must meet the minimum score. Lower the score threshold if new
posts disappear before they have time to collect votes.

[How the list is filtered](../../extensions/hackernews/item.go)
