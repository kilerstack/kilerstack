# ui-demo

Test plugin of the kilerstack panel e2e suite (`e2e/panel-plugins-ui.test.mjs`). Not for real projects.

Its ui function draws every component of the catalog (version 1) on the page "Everything", and has actions
that answer garbage, an unknown component, 300 KB, after 12 seconds or with an exception, so the test can
check that the panel stays usable.

Permissions: `read:auth.users(id,email)` for the user picker.
