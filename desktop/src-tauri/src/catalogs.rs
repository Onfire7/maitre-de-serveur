//! User Catalogs (plan C9): the Console reads a Catalog itself, through the
//! bundled maitre helper. A folder Catalog is read where it is; a git Catalog
//! is cloned into this Console's data folder and kept at its branch's head.
//! The helper runs only `catalog-index --lenient`, `catalog sync` and
//! `catalog add`, with the paths given here.
//!
//! The Maître Catalog (issue #87) is a git Catalog like the others, id
//! `maitre`. Its clone is the Console's cache: at start the Console reads it
//! as it is (`cached`), with no network, and syncs it when the Catalog page
//! opens. Beside each clone, `<id>.fetched.json` says which repository and
//! branch it holds and when it was last fetched.

use serde::{Deserialize, Serialize};
use std::path::{Path, PathBuf};
use std::process::Command;
use std::collections::HashMap;
use std::sync::{Arc, Mutex, OnceLock};

#[derive(Deserialize)]
pub struct Source {
    pub id: String,
    #[serde(default)]
    pub folder: String,
    #[serde(default)]
    pub git_url: String,
    #[serde(default)]
    pub git_branch: String,
    /// Read a git Catalog's clone as it is, without fetching, whichever
    /// branch it was last fetched from.
    #[serde(default)]
    pub cached: bool,
}

/// What `<id>.fetched.json` holds about a clone.
#[derive(Serialize, Deserialize)]
struct Fetched {
    git_url: String,
    git_branch: String,
    commit: String,
    fetched_unix_ms: i64,
}

#[derive(Serialize)]
pub struct Loaded {
    /// The Catalog's index, with `problems` for entries that do not load.
    pub index: serde_json::Value,
    /// The commit a git Catalog is at; empty for a folder.
    pub commit: String,
    /// Where the Catalog was read from on this computer.
    pub dir: String,
    /// The branch the clone holds, as it was asked for; empty for a folder.
    pub branch: String,
    /// When a git Catalog's clone was last fetched; 0 for a folder.
    pub fetched_unix_ms: i64,
}

fn valid_id(id: &str) -> bool {
    !id.is_empty() && id.len() <= 40 && id.bytes().all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'-')
}

/// One lock per clone: a sync resets its files, so nothing may read them, or
/// sync another branch, meanwhile. Catalogs do not wait for each other.
fn clone_lock(dir: &Path) -> Arc<Mutex<()>> {
    static LOCKS: OnceLock<Mutex<HashMap<PathBuf, Arc<Mutex<()>>>>> = OnceLock::new();
    let mut locks = LOCKS.get_or_init(Default::default).lock().unwrap_or_else(|e| e.into_inner());
    locks.entry(dir.to_path_buf()).or_default().clone()
}

/// Runs the helper and waits for it. A helper just written (the tests write
/// theirs; a fresh build is copied into place) can be "Text file busy" for an
/// instant while another thread's child still holds it open between fork and
/// exec, so that error is retried a few times.
fn output(helper: &Path, args: &[&str]) -> Result<std::process::Output, String> {
    let mut tries = 0;
    loop {
        match Command::new(helper).args(args).output() {
            Err(e) if e.kind() == std::io::ErrorKind::ExecutableFileBusy && tries < 20 => {
                tries += 1;
                std::thread::sleep(std::time::Duration::from_millis(10));
            }
            r => return r.map_err(|e| e.to_string()),
        }
    }
}

fn run(helper: &Path, args: &[&str]) -> Result<String, String> {
    let out = output(helper, args)?;
    if !out.status.success() {
        let err = String::from_utf8_lossy(&out.stderr).trim().trim_start_matches("maitre: ").to_string();
        return Err(if err.is_empty() { format!("maitre {} failed", args[0]) } else { err });
    }
    Ok(String::from_utf8_lossy(&out.stdout).into_owned())
}

/// A Catalog folder holds its entries in `entries/`, or is that folder itself.
fn entries_dir(dir: &Path) -> PathBuf {
    let e = dir.join("entries");
    if e.is_dir() { e } else { dir.to_path_buf() }
}

/// Read a Catalog: a folder as it is, a git repository after syncing it.
pub fn load(helper: &Path, data_dir: &Path, src: &Source) -> Result<Loaded, String> {
    if !valid_id(&src.id) {
        return Err(format!("catalog id {:?}", src.id));
    }
    let lock = clone_lock(&data_dir.join("catalogs").join(&src.id));
    let _held = lock.lock().unwrap_or_else(|e| e.into_inner());
    let mut fetched_unix_ms = 0;
    let mut branch = src.git_branch.clone();
    let (dir, commit) = if !src.git_url.is_empty() {
        let dir = data_dir.join("catalogs").join(&src.id);
        let meta = data_dir.join("catalogs").join(format!("{}.fetched.json", src.id));
        if src.cached {
            let f = std::fs::read(&meta).ok().and_then(|b| serde_json::from_slice::<Fetched>(&b).ok());
            match f {
                Some(f) if f.git_url == src.git_url && dir.is_dir() => {
                    fetched_unix_ms = f.fetched_unix_ms;
                    branch = f.git_branch;
                    (dir, f.commit)
                }
                _ => return Err("this Catalog has not been fetched on this computer yet".into()),
            }
        } else {
            let dir_s = dir.to_string_lossy().into_owned();
            let mut args = vec!["catalog", "sync"];
            if !src.git_branch.is_empty() {
                args.extend(["--branch", src.git_branch.as_str()]);
            }
            args.extend(["--", src.git_url.as_str(), dir_s.as_str()]);
            let commit = run(helper, &args)?.trim().to_string();
            fetched_unix_ms = std::time::SystemTime::now().duration_since(std::time::UNIX_EPOCH).map(|d| d.as_millis() as i64).unwrap_or(0);
            let f = Fetched { git_url: src.git_url.clone(), git_branch: src.git_branch.clone(), commit: commit.clone(), fetched_unix_ms };
            std::fs::create_dir_all(data_dir.join("catalogs")).map_err(|e| e.to_string())?;
            std::fs::write(&meta, serde_json::to_vec(&f).map_err(|e| e.to_string())?).map_err(|e| e.to_string())?;
            (dir, commit)
        }
    } else if !src.folder.is_empty() {
        let dir = PathBuf::from(&src.folder);
        if !dir.is_dir() {
            return Err(format!("{} is not a folder on this computer", src.folder));
        }
        (dir, String::new())
    } else {
        return Err("a Catalog needs a folder or a git repository".into());
    };
    let entries = entries_dir(&dir);
    let raw = run(helper, &["catalog-index", "--lenient", "--", &entries.to_string_lossy()])?;
    let index = serde_json::from_str(&raw).map_err(|e| e.to_string())?;
    Ok(Loaded { index, commit, dir: dir.to_string_lossy().into_owned(), branch, fetched_unix_ms })
}

/// Convert a Compose file into a folder Catalog (plan C10): the report and
/// entry as JSON, whether or not a bundle was written.
pub fn add(helper: &Path, folder: &str, compose: &str) -> Result<serde_json::Value, String> {
    if !Path::new(folder).is_dir() {
        return Err(format!("{folder} is not a folder on this computer"));
    }
    let out = output(helper, &["catalog", "add", "--json", "--", folder, compose])?;
    // A conversion with things to fix exits non-zero but still prints its report.
    let stdout = String::from_utf8_lossy(&out.stdout);
    if let Ok(v) = serde_json::from_str::<serde_json::Value>(&stdout) {
        return Ok(v);
    }
    Err(String::from_utf8_lossy(&out.stderr).trim().trim_start_matches("maitre: ").to_string())
}

#[cfg(all(test, unix))]
mod tests {
    use super::*;
    use std::os::unix::fs::PermissionsExt;

    /// A stand-in helper that logs its arguments and answers as maitre would.
    fn helper(dir: &Path) -> PathBuf {
        let p = dir.join("maitre");
        let log = dir.join("args.log");
        std::fs::write(&p, format!("#!/bin/sh\necho \"$@\" >> {}\ncase \"$1\" in\n  catalog-index) echo '{{\"format\":1,\"entries\":[]}}' ;;\n  catalog) echo 0123abcd ;;\nesac\n", log.display())).unwrap();
        std::fs::set_permissions(&p, std::fs::Permissions::from_mode(0o755)).unwrap();
        p
    }

    fn tmp(name: &str) -> PathBuf {
        let d = std::env::temp_dir().join(format!("maitre-catalogs-{name}-{}", std::process::id()));
        let _ = std::fs::remove_dir_all(&d);
        std::fs::create_dir_all(&d).unwrap();
        d
    }

    #[test]
    fn git_catalog_is_synced_into_the_data_folder_then_indexed() {
        let d = tmp("git");
        let h = helper(&d);
        let src = git("extras", "main", false);
        let loaded = load(&h, &d, &src).unwrap();
        assert_eq!(loaded.commit, "0123abcd");
        let log = std::fs::read_to_string(d.join("args.log")).unwrap();
        let clone = d.join("catalogs").join("extras");
        assert!(log.contains(&format!("catalog sync --branch main -- https://example.invalid/c.git {}", clone.display())), "{log}");
        assert!(log.contains(&format!("catalog-index --lenient -- {}", clone.display())), "{log}");
    }

    fn git(id: &str, branch: &str, cached: bool) -> Source {
        Source { id: id.into(), folder: String::new(), git_url: "https://example.invalid/c.git".into(), git_branch: branch.into(), cached }
    }

    #[test]
    fn a_cached_read_uses_the_clone_without_the_network() {
        let d = tmp("cached");
        let h = helper(&d);
        let fetched = load(&h, &d, &git("maitre", "stable", false)).unwrap();
        assert!(fetched.fetched_unix_ms > 0);
        std::fs::create_dir_all(d.join("catalogs").join("maitre")).unwrap();
        std::fs::write(d.join("args.log"), "").unwrap();
        let cached = load(&h, &d, &git("maitre", "stable", true)).unwrap();
        assert_eq!(cached.commit, "0123abcd");
        assert_eq!(cached.fetched_unix_ms, fetched.fetched_unix_ms);
        let log = std::fs::read_to_string(d.join("args.log")).unwrap();
        assert!(!log.contains("catalog sync"), "{log}");
        assert!(log.contains("catalog-index --lenient"), "{log}");
    }

    #[test]
    fn a_cached_read_is_refused_before_the_first_fetch_and_says_which_branch_it_holds() {
        let d = tmp("uncached");
        let h = helper(&d);
        let err = load(&h, &d, &git("maitre", "stable", true)).err().unwrap();
        assert!(err.contains("not been fetched"), "{err}");
        load(&h, &d, &git("maitre", "stable", false)).unwrap();
        std::fs::create_dir_all(d.join("catalogs").join("maitre")).unwrap();
        assert_eq!(load(&h, &d, &git("maitre", "main", true)).unwrap().branch, "stable");
        let other = Source { git_url: "https://example.invalid/other.git".into(), ..git("maitre", "stable", true) };
        assert!(load(&h, &d, &other).is_err());
    }

    #[test]
    fn folder_catalog_reads_its_entries_folder() {
        let d = tmp("folder");
        let h = helper(&d);
        let cat = d.join("mine");
        std::fs::create_dir_all(cat.join("entries")).unwrap();
        load(&h, &d, &Source { id: "mine".into(), folder: cat.to_string_lossy().into(), git_url: String::new(), git_branch: String::new(), cached: false }).unwrap();
        let log = std::fs::read_to_string(d.join("args.log")).unwrap();
        assert!(log.contains(&format!("catalog-index --lenient -- {}", cat.join("entries").display())), "{log}");
    }

    #[test]
    fn ids_are_folder_names() {
        let d = tmp("ids");
        let h = helper(&d);
        for id in ["", "../x", "A", "a/b"] {
            assert!(load(&h, &d, &Source { id: id.into(), folder: d.to_string_lossy().into(), git_url: String::new(), git_branch: String::new(), cached: false }).is_err(), "{id}");
        }
    }
}
