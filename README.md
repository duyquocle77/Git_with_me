# Git_with_me

This repo is for practicing Git. It also hosts **[Car Key Toolbox](carkey-toolbox/README.md)**, a
Go + Wails + Python desktop app for the smart car access team (tools, lab control, CI/CD, iPhone MDM).

## Git basics

```bash
# Identity for all repos
git config --global user.name  "<github_name>"
git config --global user.email "<github_email>"

# Identity for a single repo
git config --local user.name  "<github_name>"
git config --local user.email "<github_email>"
```

> Git has no `user.password` setting. Pushing to GitHub over HTTPS uses a personal access token
> (or a credential manager / SSH key), not your account password.

```bash
git init
git add .
git status -s
git commit -m "initial revision"
git remote add origin <repo_url>
git remote -v
git push -u origin main
```
