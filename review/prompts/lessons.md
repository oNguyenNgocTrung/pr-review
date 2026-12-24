## Lessons from past misses

These are kinds of defect earlier reviews missed. Check for each of them.

- A filter, scope or permission parameter added to one endpoint is often built again in a sibling endpoint that takes the same selection (bulk actions, export, distribution, assignment). Find every controller or service that builds that selection and check each accepts and applies the new parameter.
- When a client hides or disables an action for a role, check every other place the same action is offered: toolbars, context menus, swipe actions, bulk action bars, and the screen that lists archived or deleted items.
- When a client change relies on the server refusing or allowing something, read the server code if it is in the working directory (a loaded companion or submodule) and say what it does. If it is not there, do not assume: state the candidate and let the second stage mark it unverifiable.
- A link, host or URL now built from tenant or company data must be checked for every kind of tenant that can reach that code, including tenants that do not use the feature.
- A value computed inside a tenant, account or transaction scope and used outside it (or the reverse) reads the wrong data or none.
