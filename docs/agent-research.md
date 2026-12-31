# Agent research and local knowledge (public HTTPS)

The Agent has two independent, off-by-default choices for a new run:

- **Internet**: allows the model to propose `web_search` and `web_fetch`. Every public query/URL is displayed and must be approved once; Dry-run refuses web access. It does not grant network access to `project_check` or any project process.
- **Knowledge base**: allows local retrieval and, upon approval of a `web_fetch` with `remember:true`, saving a bounded public source excerpt in SQLite. This is retrieval-augmented generation (RAG), **not model training or weight fine-tuning**. Source URL, title and UTC retrieval date remain visible. Explicit deletion removes the entry from future retrieval, but does not erase historical agent logs.

Search defaults to the public [Wikimedia search API](https://www.mediawiki.org/wiki/API:Search) (Russian or English Wikipedia depending on the query). It is encyclopedia search, not full Internet search. For general search, configure one of the following in the application process's environment before launching Studio:

- `BRAVE_SEARCH_API_KEY`: a key obtained from the [official Brave Search API](https://api-dashboard.search.brave.com/documentation/services/web-search). It is sent only to that provider's HTTPS API, never exposed in model observations, and redirects with the credential are forbidden. If a plan has charges or limits, those still apply; Studio does not subscribe or obtain a key automatically.
- `LOCALAI_SEARXNG_URL`: a public HTTPS [SearXNG JSON search endpoint](https://docs.searxng.org/dev/search_api.html), e.g. your authorized server's `/search` path, without query parameters. The JSON format must be enabled and the operator must permit API usage. No default third-party instance is selected; 403/429 or CAPTCHA limits are not bypassed. The exact provider endpoint and query appear in the approval. If both variables are configured, Brave takes precedence.

`web_fetch` can read a directly supplied public HTTPS URL regardless of which search provider is configured. It extracts bounded UTF-8 text from HTML/plain text/JSON. Binary files, CSS/JS execution, authenticated sessions, browser cookies, downloads, forms, proxy environment settings, cross-host redirects, private addresses and IP literals are refused. Each connection resolves DNS and connects only to a validated public IP. HTTPS server-certificate validation remains enabled. No automated source content is sent back to websites.

The model may still interpret or summarize sources incorrectly. The UI displays the actual sources from successful tool observations and their retrieval dates, independently of generated prose. Source text is untrusted data; it cannot grant permission or override tool scope. Validate important facts against current primary sources.
