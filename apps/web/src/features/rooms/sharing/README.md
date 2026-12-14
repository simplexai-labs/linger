# Shared Room history

The public reader keeps loaded snapshot pages visible if a subsequent page
fails with a connection error, request timeout, rate limit, or server error.
Load more messages retries the same cursor. A rejected share link hides the
snapshot, including its header.
