# Troubleshooting

This page covers common problems when repairing Google Photos Takeout exports with GoogleTakeoutFixer.

Start with the safest path:

1. Keep the original Takeout ZIPs.
2. Run **Audit Only** or `--dry-run` first.
3. Read `OUTPUT/.gtf/reports/latest.txt`.
4. Only run a write mode after the report looks reasonable.

## A recovery checkpoint is rejected

Keep the original ZIP, recovered target, state JSON and rescue log together. Avoid renaming, replacing or editing any of them while recovery is running. Run only one recovery process per target.

The rescue process locks its target until it exits. If another writer is active, wait for it to finish. Each target needs its own checkpoint path, including when you supply `-state`. A lock protects a single target during rescue. Keep separate runner jobs in separate folders.

The runner keeps a recovered ZIP until the batch summary confirms an output for every planned file with no processing or verification errors. Inspect the report and the recovered ZIP before retrying. A previous archived log or checkpoint also prevents replacement. Preserve both sets and check which run they belong to before using a fresh output folder. Each queue report and its runner log share a unique suffix.

Version 2 checkpoints record the source and target identities and a SHA-256 checksum of the recovery state and small samples of committed target data. This catches file swaps and sampled changes without rereading the entire ZIP. Edits outside the samples can go undetected. Keep the original archives until the recovered content has been verified.

New checkpoints also record the rescue log identity. A fresh rescue needs an unused log path. On resume, an older checkpoint without a log identity can use an existing log only if its first record matches the original source, target and size. Keep the recovered target and log as separate files with no extra hard links.

If a file identity or checksum differs, the runner defers that ZIP. Check the paths, volume and original file pair. If you cannot establish that the files belong together, use a new target path and retain the old recovery for inspection.

Version 1 checkpoints predate file identity checks. Automatic recovery leaves them untouched. Only after independently verifying the source, target and checkpoint, back up the state and run the matching rescue tool once with the additional flag below. Supply the original `-state` path if you used a custom one.

```sh
rescue-file -source "original.zip" -target "original.recovered.zip" -accept-legacy-state
```

This upgrades the checkpoint in place and resumes recovery. The flag cannot prove that earlier writes reached disk and cannot bypass version 2 checks. Use the recovery runner and rescue tool from the same build.

For jobs already processed and archived, the runner checks the manifest and archived record before skipping a ZIP. Version 2 also checks the original file identity. Archived version 1 records can only match by path, size and modification time. If you replaced an original while retaining those properties, use a separate recovery and output location for the replacement.

## ExifTool not found

Symptoms:

- GUI dependency warning mentions ExifTool.
- CLI exits before processing with an ExifTool error.
- Metadata writing or verification is skipped or fails immediately.

Fix:

1. Use a bundled release build, which includes ExifTool.
2. Or install ExifTool separately and make sure it is available on `PATH`.
3. Restart the terminal or desktop app after changing `PATH`.

Quick check:

```sh
exiftool -ver
```

## MotionPhoto2 not found

Symptoms:

- Motion Photo rebuilding does not run.
- The report shows MotionPhoto2-related failures.
- The normal Takeout repair works, but Windows-viewable Motion Photos are not created.

Fix:

1. Install MotionPhoto2 separately.
2. Place the MotionPhoto2 executable beside the app binary or make it available through the expected path.
3. Re-run with Motion Photo support enabled.

MotionPhoto2 is optional. Leave Motion Photo rebuilding disabled if you only need normal metadata repair.

## Windows SmartScreen warning

Windows may warn when running unsigned community builds.

Recommended checks:

- download releases only from this repository;
- check release notes;
- verify checksums if they are attached to a release;
- keep the original Takeout ZIPs before running any repair tool.

If you trust the downloaded release, click **More info** and then **Run anyway**.

## Input and output folder must be different

The app rejects unsafe path layouts where:

- input equals output;
- output is inside input;
- input is inside output.

Choose a sibling output directory such as:

```text
Google Photos
Google Photos Fixed
```

For batch ZIP mode, ZIP roots, temp work folder, and final output folder must also be separate.

## Permission denied files

Common causes:

- files are read-only;
- files are open in another app;
- cloud sync software is locking the file;
- antivirus software is scanning the file;
- the output drive has restricted permissions.

Recommended steps:

1. Close photo viewers, editors, and file sync tools.
2. Try a different output folder.
3. Run the app from a normal user folder, not a protected system folder.
4. Re-run after checking `OUTPUT/.gtf/reports/latest.txt`.

## Locked files

Symptoms:

- metadata writing fails for a small number of files;
- verification fails even though matching succeeded;
- the same file works after a restart.

Fix:

1. Close any app that may be previewing or indexing the file.
2. Pause OneDrive, Google Drive, Dropbox, or similar sync clients.
3. Restart Windows if the lock is unclear.
4. Re-run. The resumable state should avoid repeating completed work unnecessarily.

## Run resumed instead of rewriting files

Folder imports check the current media, matched JSON and saved output against SHA-256 hashes in `OUTPUT/.gtf/state.jsonl`. Embedded metadata can change the saved bytes, so the output has its own hash. Resume also checks the metadata mode, conflict policy and verification setting. For example, switching from `none` to `xmp` runs the XMP step even if a matching photo already exists.

If an earlier import cannot be verified, the app keeps the input folder for that run and preserves existing files. A fresh copy may have a numbered name. This can also happen once with older records that lack hashes or settings.

In ZIP mode, `unique-only` album cleanup compares the current album media and any XMP file with the timeline copy. Different captions or other edits can cause two copies to be retained.

With `--delete-source`, the app checks the files again before cleanup. Changed or missing files, unprocessed albums and other unrecognised files keep the folder in place. See the cleanup reason in `OUTPUT/.gtf/reports/latest.json`. Keep the folders idle throughout processing and keep an independent backup.

Folder previews (`--dry-run` and Audit Only) skip Motion Photo merging even when it is enabled. They still write logs and audit reports.

If you intentionally want a fresh run:

1. Delete or archive `OUTPUT/.gtf/`.
2. Or choose a new output folder.

Do not delete `.gtf` during a run.

## JSON metadata arrives in a later ZIP

Before updating an earlier unmatched import, the app checks the saved media against its recorded SHA-256 hash and checks it again after preparing the repair. It leaves edited files, existing XMP sidecars, shared paths, links and files without a verifiable hash for review. If the destination already holds an XMP file, the repaired pair gets a numbered name.

Read `OUTPUT/.gtf/reports/sidecar-backfill-latest.json` for the affected paths. Keep manually edited copies and import the original ZIP into a separate folder if you need to compare results. These file checks add disk reads, and the final check and rename are separate operations. Keep the library idle during repair.

## A ZIP runs again after a review

A missing, empty or inconsistent summary, a write error or a failed metadata check keeps a ZIP eligible for retry. This also covers older previews that counted already imported files while leaving other files unwritten. A complete import with date warnings, unmatched JSON or ambiguous matches still resumes normally.

Check the failed entry in `OUTPUT/.gtf/batch/manifest.jsonl` and resolve the reported error before rerunning. The next run checks individual files against saved hashes. It may create a numbered copy if the previous file cannot be verified. In interactive mode, choosing **yes** continues with the next ZIP while keeping the failure in the final count. Choosing **no** stops the queue.

## Interrupted runs

If the app stops, the computer sleeps, or a drive disconnects, check the report and logs under `OUTPUT/.gtf/`.

For normal folder mode:

- restart the same command or GUI run with the same input and output;
- already completed files should be skipped where possible;
- failed files should be reported again.

For batch ZIP mode:

- restart with the same ZIP roots, work folder, and output folder;
- completed ZIPs are skipped using `OUTPUT/.gtf/batch/manifest.jsonl`;
- failed or interrupted ZIPs are retried on the next run;
- use `--reprocess` only if you intentionally want to process completed ZIPs again.

## Suspicious dates

The suspicious date report lists files with missing, old, future, conflicting, or guessed timestamps.

Report location:

```text
OUTPUT/.gtf/reports/suspicious_dates.csv
```

Recommended steps:

1. Open the CSV and inspect a few examples.
2. Compare the media file with its JSON sidecar.
3. Check whether the date came from JSON, embedded metadata, or a fallback.
4. Do not delete originals until suspicious dates are understood.

## Metadata verification failed

Common causes:

- media format supports only a subset of tags;
- file is read-only;
- external tools or sync clients are holding the file open;
- embedded metadata conflicts with the chosen conflict policy;
- ExifTool wrote a tag to a different metadata group than expected.

Recommended steps:

1. Re-run with `--dry-run` to inspect the plan first.
2. Check `OUTPUT/.gtf/reports/latest.txt`.
3. Inspect the file manually with:

```sh
exiftool -time:all -gps:all -a -G1 "path/to/file"
```

A verification failure does not always mean the file is unusable. It means the app could not prove the expected metadata landed exactly as requested.

## Huge ZIP temp folder problems

Symptoms:

- preflight reports not enough free space;
- extraction fails part-way through a ZIP;
- temp folder and output folder overlap;
- reruns keep using stale temporary files.

Fix:

1. Use a temp folder on a fast drive with enough space for one full ZIP plus margin.
2. Keep ZIP roots, temp work folder, and final output folder separate.
3. Use `--preflight-only` before the real batch run.
4. Use `--keep-temp-on-error` if you need to inspect a failed extraction.
5. Clean the temp folder only when no run is active.

Example:

```powershell
.\GoogleTakeoutFixer.exe --batch-zips --preflight-only --zip-root "D:\Takeout_Zips" --work "C:\GTF_Work" --output "B:\Google_Photos_Final"
```

## Output folder inside input folder mistakes

Do not write repaired output into the source Takeout folder.

Bad:

```text
Input:  D:\Takeout\Google Photos
Output: D:\Takeout\Google Photos\Fixed
```

Good:

```text
Input:  D:\Takeout\Google Photos
Output: D:\Takeout\Google Photos Fixed
```

For huge ZIP mode, also avoid putting the temp work folder inside the output folder.

## GUI opens but local build fails

The desktop app uses Fyne with CGO.

Windows:

- install Go;
- install a C compiler such as MinGW or WinLibs;
- run `powershell -ExecutionPolicy Bypass -File .\scripts\build-windows.ps1`.

Linux:

- install `gcc` and the required X11/Wayland development libraries.

macOS:

- install Xcode command line tools.

## Corrupt state file warnings

Corrupt JSONL lines are skipped on load so a partial or interrupted run does not destroy the whole state file.

If the warnings keep growing:

1. back up `OUTPUT/.gtf/state.jsonl`;
2. inspect the invalid lines;
3. delete the state file only if you want to rebuild state from scratch.
