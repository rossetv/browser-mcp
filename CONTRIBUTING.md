# Contributing

Report a vulnerability [privately](SECURITY.md), not here.

You need Go as in `go.mod`, Node 22.15 or later, [golangci-lint](https://golangci-lint.run),
[gitleaks](https://github.com/gitleaks/gitleaks), [jq](https://jqlang.org), Google Chrome (without it the tests that drive
it are skipped) and Docker.

```sh
make dev                           # the whole stack on this machine, with a made-up site and sign-in
make check                         # secret scan of all history, then verify
make verify                        # gofmt, go vet, golangci-lint, the Go and page tests
make e2e                           # the whole stack, end to end (Docker)
sh deploy/test/deploy_test.sh      # the deployment files (Docker)
sh image/test.sh                   # the image (Docker)
make hooks                         # before every push: scan what is pushed, then make verify
```

## Private words

This repository is public. To stop your own name, domains, addresses or machines from reaching it, list them one word a
line in `private-words`, in git's common directory:

```sh
echo "$(git rev-parse --git-common-dir)/private-words"   # where the file goes
```

The scan fails when a commit, its message or a file name holds one of them, whatever the case, and never prints the
word. All worktrees share the list, and git never commits it. GitHub's checks do not have it, so this is yours to run.

## Send it

- One logical change per commit, signed, named `type(scope): lower-case description`, such as
  `feat(egress): refuse an address at home`.
- Add a test that fails without your change.
- Use made-up names, `example.com` addresses and documentation IPs such as `192.0.2.1`, in tests and pictures too.
- Comment only a why that the code cannot show.
- The README's picture is drawn with a drawing kit that is not part of the repository, so change its words by hand in
  both `docs/pictures/source/how-it-works.html` and `docs/images/how-it-works.svg`.

## Keep the weekly rebuild on

For maintainers: every Monday `CI` builds `main` again, which brings Debian's security fixes into `latest`. GitHub
[turns scheduled workflows off](https://docs.github.com/en/actions/how-tos/manage-workflow-runs/disable-and-enable-workflows)
in a public repository after 60 days without activity, and the rebuild stops. `gh workflow list --all` then shows
`disabled_inactivity`, as does a banner on the workflow's page under **Actions**. Turn it on again there, or:

```sh
gh workflow enable ci.yml
gh workflow enable codeql.yml
```
