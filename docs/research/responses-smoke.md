# Live Responses smoke check

Outside CI, supply `DEEPSEEK_API_KEY` in the environment and run:

```sh
go build -o gamma ./cmd/gamma
python3 docs/research/responses-smoke.py ./gamma deepseek deepseek-flash
```

The runner creates a temporary Git repository with one modified file of an unpredictable name. It verifies exactly one `git_status` invocation, its matching result, a subsequent streamed answer containing the filename, and an unchanged Git index. Only the synthetic prompt and Git result are sent. The script does not print raw provider output.

The production `deepseek` selection passed this check on Linux with Go 1.25 and `deepseek-flash`. The existing offline fixture separately verifies early text delivery and HTTP cancellation. No native OpenAI account was used. To check that service separately, supply `OPENAI_API_KEY` and run the same script with `openai` and an eligible model. See [issue #7](https://github.com/juev/gamma/issues/7) for the verified commit.
