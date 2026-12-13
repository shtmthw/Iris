//! The key document checker (KEY-SERVER.md section 6). It walks the JSON once
//! and builds no tree: it only proves the file has the shape of
//! KEY-ROUTING.md section 3. Service names and slot counts are the Go side's
//! business; it warns about those itself.

/// Largest accepted file.
pub const MAX_BYTES: usize = 64 * 1024;
/// Deepest accepted nesting.
pub const MAX_DEPTH: usize = 8;
/// Most strings in one `keys` array.
pub const MAX_SLOTS: usize = 3;
/// Longest accepted key, in bytes after unescaping.
pub const MAX_KEY_BYTES: usize = 512;

/// The first problem found, with the byte offset where it was found.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct CheckError {
    pub offset: usize,
    pub msg: &'static str,
}

impl std::fmt::Display for CheckError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        write!(f, "byte {}: {}", self.offset, self.msg)
    }
}

type R<T> = Result<T, CheckError>;

/// Checks a key document.
pub fn check(b: &[u8]) -> R<()> {
    if b.len() > MAX_BYTES {
        return Err(CheckError {
            offset: MAX_BYTES,
            msg: "file is larger than 64 KiB",
        });
    }
    if let Err(e) = std::str::from_utf8(b) {
        return Err(CheckError {
            offset: e.valid_up_to(),
            msg: "not valid UTF-8",
        });
    }
    let mut p = Parser { b, i: 0 };
    p.ws();
    p.top()?;
    p.ws();
    if p.i != b.len() {
        return p.err("data after the top-level object");
    }
    Ok(())
}

struct Parser<'a> {
    b: &'a [u8],
    i: usize,
}

/// What a string held, after unescaping.
struct Str {
    start: usize,
    end: usize, // raw span inside the quotes
    len: usize, // decoded length in bytes
    control: bool,
}

impl<'a> Parser<'a> {
    fn err<T>(&self, msg: &'static str) -> R<T> {
        Err(CheckError {
            offset: self.i,
            msg,
        })
    }

    fn peek(&self) -> Option<u8> {
        self.b.get(self.i).copied()
    }

    fn ws(&mut self) {
        while let Some(c) = self.peek() {
            if c == b' ' || c == b'\t' || c == b'\n' || c == b'\r' {
                self.i += 1;
            } else {
                break;
            }
        }
    }

    fn expect(&mut self, c: u8, msg: &'static str) -> R<()> {
        if self.peek() == Some(c) {
            self.i += 1;
            Ok(())
        } else {
            self.err(msg)
        }
    }

    fn raw(&self, s: &Str) -> &'a [u8] {
        &self.b[s.start..s.end]
    }

    /// The top-level object: needs "version": 1 and a "keys" object.
    fn top(&mut self) -> R<()> {
        let open = self.i;
        self.expect(b'{', "top level must be an object")?;
        let (mut version, mut keys) = (false, false);
        self.members(1, |p, name| {
            match name {
                b"version" => {
                    let at = p.i;
                    let num = p.number()?;
                    if num != b"1" {
                        p.i = at;
                        return p.err("version must be 1");
                    }
                    version = true;
                }
                b"keys" => {
                    p.keys_object()?;
                    keys = true;
                }
                _ => p.value(2)?,
            }
            Ok(())
        })?;
        if !version {
            return Err(CheckError {
                offset: open,
                msg: "missing \"version\": 1",
            });
        }
        if !keys {
            return Err(CheckError {
                offset: open,
                msg: "missing \"keys\" object",
            });
        }
        Ok(())
    }

    /// The "keys" object: every value is an array of at most 3 strings.
    fn keys_object(&mut self) -> R<()> {
        self.expect(b'{', "\"keys\" must be an object")?;
        self.members(2, |p, _| {
            p.expect(b'[', "each service must be an array of strings")?;
            p.ws();
            if p.peek() == Some(b']') {
                p.i += 1;
                return Ok(());
            }
            let mut n = 0;
            loop {
                p.ws();
                let at = p.i;
                if p.peek() != Some(b'"') {
                    return p.err("each service must be an array of strings");
                }
                let s = p.string()?;
                n += 1;
                if n > MAX_SLOTS {
                    p.i = at;
                    return p.err("more than 3 keys for one service");
                }
                if s.len > MAX_KEY_BYTES {
                    p.i = at;
                    return p.err("key longer than 512 bytes");
                }
                if s.control {
                    p.i = at;
                    return p.err("control character in a key");
                }
                p.ws();
                match p.peek() {
                    Some(b',') => p.i += 1,
                    Some(b']') => {
                        p.i += 1;
                        return Ok(());
                    }
                    _ => return p.err("expected , or ] in array"),
                }
            }
        })
    }

    /// Walks the members of an object whose `{` was just read, calling f
    /// after each name's `:`. depth is the object's own depth.
    fn members<F>(&mut self, depth: usize, mut f: F) -> R<()>
    where
        F: FnMut(&mut Self, &[u8]) -> R<()>,
    {
        if depth > MAX_DEPTH {
            return self.err("nested deeper than 8");
        }
        self.ws();
        if self.peek() == Some(b'}') {
            self.i += 1;
            return Ok(());
        }
        loop {
            self.ws();
            if self.peek() != Some(b'"') {
                return self.err("expected a member name");
            }
            let name = self.string()?;
            self.ws();
            self.expect(b':', "expected :")?;
            self.ws();
            let raw = self.raw(&name);
            f(self, raw)?;
            self.ws();
            match self.peek() {
                Some(b',') => {
                    self.i += 1;
                    self.ws();
                    if self.peek() == Some(b'}') {
                        return self.err("trailing comma");
                    }
                }
                Some(b'}') => {
                    self.i += 1;
                    return Ok(());
                }
                _ => return self.err("expected , or } in object"),
            }
        }
    }

    /// Any JSON value at the given depth.
    fn value(&mut self, depth: usize) -> R<()> {
        self.ws();
        match self.peek() {
            Some(b'{') => {
                self.i += 1;
                self.members(depth, |p, _| p.value(depth + 1))
            }
            Some(b'[') => {
                if depth > MAX_DEPTH {
                    return self.err("nested deeper than 8");
                }
                self.i += 1;
                self.ws();
                if self.peek() == Some(b']') {
                    self.i += 1;
                    return Ok(());
                }
                loop {
                    self.value(depth + 1)?;
                    self.ws();
                    match self.peek() {
                        Some(b',') => {
                            self.i += 1;
                            self.ws();
                            if self.peek() == Some(b']') {
                                return self.err("trailing comma");
                            }
                        }
                        Some(b']') => {
                            self.i += 1;
                            return Ok(());
                        }
                        _ => return self.err("expected , or ] in array"),
                    }
                }
            }
            Some(b'"') => self.string().map(|_| ()),
            Some(b't') => self.literal(b"true"),
            Some(b'f') => self.literal(b"false"),
            Some(b'n') => self.literal(b"null"),
            Some(c) if c == b'-' || c.is_ascii_digit() => self.number().map(|_| ()),
            Some(_) => self.err("unexpected character"),
            None => self.err("unexpected end of file"),
        }
    }

    fn literal(&mut self, word: &[u8]) -> R<()> {
        if self.b[self.i..].starts_with(word) {
            self.i += word.len();
            Ok(())
        } else {
            self.err("bad literal")
        }
    }

    /// A number; returns its raw text.
    fn number(&mut self) -> R<&'a [u8]> {
        let start = self.i;
        if self.peek() == Some(b'-') {
            self.i += 1;
        }
        match self.peek() {
            Some(b'0') => self.i += 1,
            Some(c) if c.is_ascii_digit() => self.digits(),
            _ => return self.err("bad number"),
        }
        if self.peek() == Some(b'.') {
            self.i += 1;
            if !self.peek().is_some_and(|c| c.is_ascii_digit()) {
                return self.err("bad number");
            }
            self.digits();
        }
        if matches!(self.peek(), Some(b'e') | Some(b'E')) {
            self.i += 1;
            if matches!(self.peek(), Some(b'+') | Some(b'-')) {
                self.i += 1;
            }
            if !self.peek().is_some_and(|c| c.is_ascii_digit()) {
                return self.err("bad number");
            }
            self.digits();
        }
        Ok(&self.b[start..self.i])
    }

    fn digits(&mut self) {
        while self.peek().is_some_and(|c| c.is_ascii_digit()) {
            self.i += 1;
        }
    }

    /// A string starting at the opening quote.
    fn string(&mut self) -> R<Str> {
        self.i += 1; // the opening quote
        let start = self.i;
        let (mut len, mut control) = (0usize, false);
        loop {
            let Some(c) = self.peek() else {
                return Err(CheckError {
                    offset: start - 1,
                    msg: "unterminated string",
                });
            };
            match c {
                b'"' => {
                    let end = self.i;
                    self.i += 1;
                    return Ok(Str {
                        start,
                        end,
                        len,
                        control,
                    });
                }
                b'\\' => {
                    self.i += 1;
                    match self.peek() {
                        Some(b'"') | Some(b'\\') | Some(b'/') => len += 1,
                        Some(b'b') | Some(b'f') | Some(b'n') | Some(b'r') | Some(b't') => {
                            len += 1;
                            control = true;
                        }
                        Some(b'u') => {
                            let cp = self.hex4()?;
                            if (0xD800..0xDC00).contains(&cp) {
                                // A high surrogate must be followed by a low one.
                                if self.b.get(self.i + 1) != Some(&b'\\')
                                    || self.b.get(self.i + 2) != Some(&b'u')
                                {
                                    return self.err("unpaired surrogate");
                                }
                                self.i += 2;
                                let lo = self.hex4()?;
                                if !(0xDC00..0xE000).contains(&lo) {
                                    return self.err("unpaired surrogate");
                                }
                                len += 4;
                            } else if (0xDC00..0xE000).contains(&cp) {
                                return self.err("unpaired surrogate");
                            } else {
                                if cp < 0x20 || cp == 0x7F || (0x80..0xA0).contains(&cp) {
                                    control = true;
                                }
                                len += match cp {
                                    0..=0x7F => 1,
                                    0x80..=0x7FF => 2,
                                    _ => 3,
                                };
                            }
                        }
                        _ => return self.err("bad escape"),
                    }
                    self.i += 1;
                }
                0x00..=0x1F => return self.err("control character in a string"),
                _ => {
                    if c == 0x7F {
                        control = true;
                    }
                    // A C1 control (U+0080..U+009F) is encoded as C2 80..C2 9F.
                    if c == 0xC2
                        && self
                            .b
                            .get(self.i + 1)
                            .is_some_and(|n| (0x80..0xA0).contains(n))
                    {
                        control = true;
                    }
                    len += 1;
                    self.i += 1;
                }
            }
        }
    }

    /// Reads the 4 hex digits after `\u` (self.i is on the `u`), leaving
    /// self.i on the last digit.
    fn hex4(&mut self) -> R<u32> {
        let mut v = 0u32;
        for k in 1..=4 {
            let Some(c) = self.b.get(self.i + k) else {
                return self.err("bad \\u escape");
            };
            let d = match c {
                b'0'..=b'9' => c - b'0',
                b'a'..=b'f' => c - b'a' + 10,
                b'A'..=b'F' => c - b'A' + 10,
                _ => return self.err("bad \\u escape"),
            };
            v = v * 16 + d as u32;
        }
        self.i += 4;
        Ok(v)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    const EXAMPLE: &str = r#"{
  "version": 1,
  "keys": {
    "openrouter": ["", "", ""],
    "anthropic":  ["", "", ""],
    "openai":     ["", "", ""],
    "deepseek":   ["", "", ""],
    "pexels":     ["", "", ""],
    "pixabay":    ["", "", ""],
    "youtube":    [""],
    "europeana":  [""]
  }
}"#;

    fn rejects(doc: &[u8], want: &str) -> CheckError {
        let e = check(doc).expect_err("accepted a bad document");
        assert!(e.msg.contains(want), "got {e}, want {want}");
        e
    }

    #[test]
    fn accepts_section_3_example() {
        check(EXAMPLE.as_bytes()).unwrap();
        check(b"{\"keys\":{\"pexels\":[\"a\\u00e9b\",\"x\\ud83d\\ude00\"]},\"version\":1,\"note\":{\"a\":[1,2.5e3,true,null]}}").unwrap();
    }

    #[test]
    fn rejects_bad_documents_with_offsets() {
        let e = rejects(br#"{"version": 2, "keys": {}}"#, "version must be 1");
        assert_eq!(e.offset, 12);
        rejects(br#"{"version":1,"keys":[]}"#, "must be an object");
        rejects(
            br#"{"version":1,"keys":{"pexels":["a","b","c","d"]}}"#,
            "more than 3",
        );
        rejects(
            br#"{"version":1,"keys":{"pexels":["a\nb"]}}"#,
            "control character",
        );
        rejects(
            b"{\"version\":1,\"keys\":{\"pexels\":[\"a\x01\"]}}",
            "control character",
        );
        rejects(
            br#"{"version":1,"keys":{},"x":[[[[[[[[[1]]]]]]]]]}"#,
            "deeper than 8",
        );
        let big = format!(
            r#"{{"version":1,"keys":{{}},"pad":"{}"}}"#,
            "x".repeat(MAX_BYTES)
        );
        rejects(big.as_bytes(), "64 KiB");
        let e = rejects(b"{\"version\":1,\"keys\":{\"p\":[\"\xff\"]}}", "UTF-8");
        assert_eq!(e.offset, 27);
        rejects(
            br#"{"version":1,"keys":{"pexels":["a",]}}"#,
            "array of strings",
        );
        rejects(
            br#"{"version":1,"keys":{"pexels":["a"],}}"#,
            "trailing comma",
        );
        rejects(br#"{"version":1,"keys":{"pexels":["abc]}}"#, "unterminated");
        rejects(br#"{"version":1}"#, "missing \"keys\"");
        rejects(br#"{"keys":{}}"#, "missing \"version\"");
        rejects(br#"{"version":1,"keys":{}} x"#, "after the top-level");
        let long = format!(r#"{{"version":1,"keys":{{"p":["{}"]}}}}"#, "k".repeat(513));
        rejects(long.as_bytes(), "longer than 512");
        rejects(br#"{"version":1,"keys":{"p":[1]}}"#, "array of strings");
    }

    #[test]
    fn nesting_at_the_limit_is_fine() {
        check(br#"{"version":1,"keys":{},"x":[[[[[[[1]]]]]]]}"#).unwrap();
    }
}
