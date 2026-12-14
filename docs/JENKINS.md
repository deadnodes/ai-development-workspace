# Jenkins read-only history

Create a Jenkins connection with `create_jenkins_connection`, using an HTTPS base URL, a `file:` reference under `RCP_SECRET_DIR`, and optionally a PEM CA reference. The token file contains `username:api_token`. Use an API token for a dedicated read-only Jenkins user with **Overall/Read** and **Job/Read**. Grant the connection to the Product, then add selected full job names with `watch_jenkins_job` (for example `folder/app` or `folder/app/main`).

RCP polls watched jobs and exposes builds in Pipelines (`source=jenkins`) and `list_pipelines`. It records build number, normalized and raw result, commit, branch, author, Jenkins link, image reference, start time, and duration. BuildData is preferred for SHA/branch; change-set author and causes are fallbacks. An `image_parameter` takes precedence. Otherwise RCP searches the build description for a tagged or digested image reference. Descriptions themselves are not retained.

The Jenkins adapter only makes bounded GET requests. It never triggers, stops, edits, or otherwise writes to Jenkins. Jenkins builds use the shared `RCP_RUNTIME_OBSERVATION_RETENTION` policy (default 48 hours); the latest three per watched job are always retained. Unwatching removes the local job and its observations, without changing Jenkins.
