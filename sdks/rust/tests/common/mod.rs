//! A fake ingest server, small enough to need no HTTP library.
#![allow(dead_code)]

use std::io::{BufRead, BufReader, Read, Write};
use std::net::{TcpListener, TcpStream};
use std::sync::{Arc, Mutex};
use std::thread;
use std::time::{Duration, Instant};

use flate2::read::GzDecoder;
use serde_json::{json, Value};

#[derive(Clone)]
pub struct Request {
    pub at: Instant,
    pub line: String,
    pub headers: Vec<(String, String)>,
    pub bytes: usize,
    pub events: Vec<Value>,
    pub delivered: bool,
}

impl Request {
    pub fn header(&self, name: &str) -> &str {
        self.headers.iter().find(|(k, _)| k.eq_ignore_ascii_case(name)).map_or("", |(_, v)| v)
    }
}

pub struct Server {
    pub url: String,
    requests: Arc<Mutex<Vec<Request>>>,
}

pub fn dropped(event: &Value) -> bool {
    event["message"] == "lens.dropped"
}

impl Server {
    /// Answers in order, the last one repeats. No answers means always 200.
    pub fn start(answers: Vec<Value>) -> Server {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let url = format!("http://{}", listener.local_addr().unwrap());
        let requests = Arc::new(Mutex::new(Vec::new()));
        let seen = requests.clone();
        thread::spawn(move || {
            for stream in listener.incoming().flatten() {
                let (seen, answers) = (seen.clone(), answers.clone());
                thread::spawn(move || while serve(&stream, &seen, &answers).is_some() {});
            }
        });
        Server { url, requests }
    }

    pub fn requests(&self) -> Vec<Request> {
        self.requests.lock().unwrap().clone()
    }

    /// The events that got a 200, `lens.dropped` included.
    pub fn delivered(&self) -> Vec<Value> {
        self.requests().into_iter().filter(|r| r.delivered).flat_map(|r| r.events).collect()
    }
}

fn serve(mut stream: &TcpStream, seen: &Mutex<Vec<Request>>, answers: &[Value]) -> Option<()> {
    let mut reader = BufReader::new(stream);
    let mut lines = Vec::new();
    loop {
        let mut line = String::new();
        if reader.read_line(&mut line).ok()? == 0 {
            return None;
        }
        if line == "\r\n" {
            break;
        }
        lines.push(line.trim_end().to_owned());
    }
    let headers: Vec<_> = lines[1..].iter().filter_map(|l| l.split_once(": ")).map(|(k, v)| (k.to_owned(), v.to_owned())).collect();
    let length = headers.iter().find(|(k, _)| k.eq_ignore_ascii_case("content-length")).unwrap().1.parse().unwrap();
    let mut body = vec![0; length];
    reader.read_exact(&mut body).ok()?;
    let mut text = String::new();
    GzDecoder::new(&body[..]).read_to_string(&mut text).expect("valid gzip");
    let events: Vec<Value> = text.lines().map(|l| serde_json::from_str(l).expect("valid NDJSON")).collect();
    let bytes = text.lines().zip(&events).filter(|(_, e)| !dropped(e)).map(|(l, _)| l.len() + 1).sum();

    let mut seen = seen.lock().unwrap();
    let answer = answers.get(seen.len()).or(answers.last()).cloned().unwrap_or(json!({"status": 200}));
    let count = events.len();
    let delivered = answer["status"] == 200;
    seen.push(Request { at: Instant::now(), line: lines[0].clone(), headers, bytes, events, delivered });
    drop(seen);

    if answer["reset"] == true {
        return None;
    }
    if answer["hang"] == true {
        thread::sleep(Duration::from_secs(60));
    }
    let extra: String =
        answer["headers"].as_object().into_iter().flatten().map(|(k, v)| format!("{k}: {}\r\n", v.as_str().unwrap())).collect();
    let body = json!({"ingested": count, "failed": 0, "failures": []}).to_string();
    write!(stream, "HTTP/1.1 {} X\r\n{extra}Content-Length: {}\r\n\r\n{body}", answer["status"], body.len()).ok()
}
