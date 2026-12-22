// Tauri shell for Tomo. The Rust side is thin: it drives the bundled `tomo` CLI
// (declared as a sidecar in tauri.conf.json) and relays its JSON output to the
// frontend — search returns the parsed result, download streams NDJSON progress
// events as `tomo://progress`.
use serde_json::Value;
use std::{collections::HashMap, sync::Mutex};
use tauri::{async_runtime::Receiver, AppHandle, Emitter, Manager, RunEvent};
use tauri_plugin_shell::{
    process::{CommandChild, CommandEvent},
    ShellExt,
};

/// Downloads in progress, by process ID. The shell plugin only stops processes
/// started from JavaScript when the app closes, so these are ours to stop.
#[derive(Default)]
struct Downloads(Mutex<HashMap<u32, CommandChild>>);

impl Downloads {
    fn stop_all(&self) {
        for (_, child) in self.0.lock().unwrap().drain() {
            let _ = child.kill();
        }
    }
}

/// Search every searchable source (or just `source`) and return the parsed JSON.
#[tauri::command]
async fn search(
    app: AppHandle,
    query: String,
    source: String,
    limit: u32,
) -> Result<Value, String> {
    let lim = if limit == 0 { 10 } else { limit };
    let mut args: Vec<String> = vec![
        "search".into(),
        "--json".into(),
        "--limit".into(),
        lim.to_string(),
    ];
    if !source.is_empty() {
        args.push("--source".into());
        args.push(source);
    }
    args.push(query);

    let output = app
        .shell()
        .sidecar("tomo")
        .map_err(|e| e.to_string())?
        .args(args)
        .output()
        .await
        .map_err(|e| e.to_string())?;

    if !output.status.success() {
        return Err(String::from_utf8_lossy(&output.stderr).trim().to_string());
    }
    serde_json::from_slice(&output.stdout).map_err(|e| e.to_string())
}

/// Download a series, emitting each NDJSON progress line as a `tomo://progress`
/// event. Resolves when the sidecar exits, or fails with its stderr if it exits
/// with an error.
#[tauri::command]
async fn download(
    app: AppHandle,
    url: String,
    chapters: String,
    out: String,
) -> Result<(), String> {
    let mut args: Vec<String> = vec!["--json".into(), "--out".into(), out];
    if !chapters.trim().is_empty() {
        args.push("--chapters".into());
        args.push(chapters);
    }
    args.push(url);

    let (rx, child) = app
        .shell()
        .sidecar("tomo")
        .map_err(|e| e.to_string())?
        .args(args)
        .spawn()
        .map_err(|e| e.to_string())?;

    let pid = child.pid();
    let downloads = app.state::<Downloads>();
    downloads.0.lock().unwrap().insert(pid, child);

    let res = relay(rx, |v| {
        let _ = app.emit("tomo://progress", v);
    })
    .await;
    // relay can give up while the sidecar still runs; if it has exited, this
    // does nothing.
    if let Some(child) = downloads.0.lock().unwrap().remove(&pid) {
        let _ = child.kill();
    }
    res
}

/// Pass each NDJSON line of a running download to `emit` until the sidecar
/// exits. Stderr can still arrive after `Terminated`, so read to the end.
async fn relay(mut rx: Receiver<CommandEvent>, emit: impl Fn(Value)) -> Result<(), String> {
    let mut code = None;
    let mut stderr = Vec::new();
    while let Some(event) = rx.recv().await {
        match event {
            CommandEvent::Stdout(line) => {
                if let Ok(v) = serde_json::from_slice::<Value>(&line) {
                    emit(v);
                }
            }
            CommandEvent::Stderr(line) => {
                stderr.extend(line);
            }
            CommandEvent::Error(err) => {
                return Err(err);
            }
            CommandEvent::Terminated(payload) => {
                code = payload.code;
            }
            _ => {}
        }
    }
    if code == Some(0) {
        return Ok(());
    }
    let msg = String::from_utf8_lossy(&stderr).trim().to_string();
    if msg.is_empty() {
        return Err("tomo stopped unexpectedly".to_string());
    }
    Err(msg)
}

/// A sensible default output directory (~/Downloads/Tomo, falling back to home).
#[tauri::command]
fn default_output_dir(app: AppHandle) -> String {
    let base = app
        .path()
        .download_dir()
        .or_else(|_| app.path().home_dir());
    match base {
        Ok(p) => p.join("Tomo").to_string_lossy().to_string(),
        Err(_) => "Tomo".to_string(),
    }
}

#[cfg_attr(mobile, tauri::mobile_entry_point)]
pub fn run() {
    tauri::Builder::default()
        .plugin(tauri_plugin_shell::init())
        .manage(Downloads::default())
        .invoke_handler(tauri::generate_handler![search, download, default_output_dir])
        .build(tauri::generate_context!())
        .expect("error while running tauri application")
        .run(|app, event| {
            if let RunEvent::Exit = event {
                app.state::<Downloads>().stop_all();
            }
        });
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::cell::RefCell;
    use tauri::async_runtime::{block_on, channel};
    use tauri_plugin_shell::process::TerminatedPayload;

    fn run_relay(events: Vec<CommandEvent>) -> (Result<(), String>, Vec<Value>) {
        let seen = RefCell::new(Vec::new());
        let res = block_on(async {
            let (tx, rx) = channel(events.len());
            for e in events {
                tx.send(e).await.unwrap();
            }
            drop(tx);
            relay(rx, |v| seen.borrow_mut().push(v)).await
        });
        (res, seen.into_inner())
    }

    fn exit(code: Option<i32>) -> CommandEvent {
        CommandEvent::Terminated(TerminatedPayload { code, signal: None })
    }

    #[test]
    fn early_failure_returns_stderr() {
        let (res, seen) = run_relay(vec![
            CommandEvent::Stdout(br#"{"event":"fetching"}"#.to_vec()),
            exit(Some(1)),
            CommandEvent::Stderr(b"error: no source matches\n".to_vec()),
            CommandEvent::Stderr(b"run tomo with no args\n".to_vec()),
        ]);
        assert_eq!(
            res,
            Err("error: no source matches\nrun tomo with no args".to_string())
        );
        assert_eq!(seen.len(), 1);
    }

    #[test]
    fn killed_without_output_is_an_error() {
        assert!(run_relay(vec![exit(None)]).0.is_err());
    }

    #[test]
    fn success_ignores_stderr_notes() {
        let (res, seen) = run_relay(vec![
            CommandEvent::Stderr(b"note: something minor".to_vec()),
            CommandEvent::Stdout(br#"{"event":"done"}"#.to_vec()),
            exit(Some(0)),
        ]);
        assert_eq!(res, Ok(()));
        assert_eq!(seen.len(), 1);
    }
}
