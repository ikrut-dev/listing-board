# Notes

One suggestion I rejected: the assistant proposed enforcing "one running sheet per account" only in the `POST /start` handler, by listing the account's sheets and returning 409 if one was already running. Two concurrent starts of different sheets can both pass that check, so I kept the check for the friendly error but made Postgres the source of truth with a partial unique index (`jobs_one_running_per_user ... WHERE status = 'running'`) and mapped the unique violation to 409.

How I checked it: `TestConcurrentStartsOfTwoSheetsRunOnlyOne` and `TestConcurrentStartsChooseOneRunID` fire parallel starts and assert exactly one sheet runs with one `runId`; `go test ./...` passes. I also ran `docker compose up --build`, started a sheet, killed the worker with `docker compose stop worker` mid-run, confirmed the sheet stayed `running`, then `docker compose start worker` and watched it continue from the first pending step with the same `runId`.
