# pages-demo

Test plugin of the kilerstack panel e2e suite (`e2e/panel-plugins.test.mjs`). Not for real projects.

It has no client API. Its pages show a stats block, a table with paging and a markdown and an alert block whose
text tries to inject markup. The page "Guarded" holds statements a page must refuse.

Permissions: none beyond its own schema. The secret `API_KEY` is required only to test the setup flow.

<script>alert('readme')</script> [bad link](javascript:alert(1))
