# Member 02 · one genuine contribution

The maintainer starts from the complete 01_Final_Project on main. Wait for that initial push. Install Git, sign in to GitHub with your own account and accept repository access. Extract this member ZIP **outside** the clone. Check your Git name and email before your first commit.

## 1. Clone and branch

Open PowerShell in the folder that contains the extracted Member_02 folder. Replace OWNER/REPO with the shared GitHub path. Use a fresh folder for this clone.

```powershell
git clone https://github.com/OWNER/REPO.git pulsemetrics-02
cd pulsemetrics-02
git switch main
git pull --ff-only origin main
git switch -c member-02/sender
git rev-parse HEAD
```

## 2. Do the work

Follow README.md and Responsibility_Guide.md. Trace one valid fixture line and one malformed line through the parser. Record the changes in parsed observations and rejection reasons. Copy just the worksheet. If it already exists, check with the maintainer before replacing anyone's work.

```powershell
New-Item -ItemType Directory -Force docs/evidence
Copy-Item ../Member_02/Contribution/docs/evidence/02-sender.md docs/evidence/02-sender.md -Confirm
```

Open `docs/evidence/02-sender.md` in an editor. Replace every prompt with your own verified findings. Record anything you could not test. No blank template commits. Leave Reference, personal PDFs, screenshots with private information, data, executables and virtual environments outside your commit.

## 3. Check, commit and push

```powershell
git status --short
git add -- docs/evidence/02-sender.md
git diff --cached --check
git diff --cached
git commit -m "Document sender verification evidence"
git push -u origin member-02/sender
```

Continue only if the staged diff contains your completed evidence file alone. If another file is staged, use `git restore --staged -- FILE` with its real path and recheck.

## 4. Open a pull request

Choose Compare & pull request. Base is main. Compare is member-02/sender. Describe the actual check, result and limitation. Link the relevant file. Request the maintainer to integrate it. To update the PR, edit the same file, stage that path, commit and push again. Never force-push.

If main has advanced, commit your work first. Run `git fetch origin` then `git merge origin/main`. If a conflict is unclear, run `git merge --abort` and coordinate ownership. After merge, run `git switch main` then `git pull --ff-only origin main`. Verify that your evidence is visible on main.
