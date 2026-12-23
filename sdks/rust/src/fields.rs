use std::error::Error;
use std::fmt::{self, Write};
use std::time::SystemTime;

use serde::Serialize;
use serde_json::{Map, Value};

use crate::encode::rfc3339;

const MAX_CAUSES: usize = 5;

/// The structured values of an event. They end up at the top level of the event.
///
/// Most calls use `serde_json::json!({..})` instead. `Fields` adds what JSON has no type for:
/// NaN and infinities, times, bytes and errors.
///
/// ```
/// use lens_logs::Fields;
/// let f = Fields::new().set("ratio", f64::NAN).set("at", std::time::SystemTime::now());
/// ```
#[derive(Clone, Debug, Default, PartialEq)]
pub struct Fields(pub(crate) Map<String, Value>);

impl Fields {
    /// No fields.
    pub fn new() -> Self {
        Self::default()
    }

    /// Sets one field.
    pub fn set(mut self, key: impl Into<String>, value: impl IntoField) -> Self {
        self.0.insert(key.into(), value.into_field());
        self
    }

    /// Sets a field to any serde value. If it fails to serialize, the field becomes `[unserializable]`.
    pub fn serialize(self, key: impl Into<String>, value: &impl Serialize) -> Self {
        self.set(key, serde_json::to_value(value).unwrap_or_else(|_| "[unserializable]".into()))
    }

    /// Sets the field `error` to `{type, message, cause?}`.
    pub fn error(self, error: &(dyn Error + 'static)) -> Self {
        self.set("error", error_value(error, 0))
    }

    pub(crate) fn extend(&mut self, other: Fields) {
        self.0.extend(other.0);
    }
}

/// The fields for an error: `{"error": {type, message, cause?}}`.
pub fn error(error: &(dyn Error + 'static)) -> Fields {
    Fields::new().error(error)
}

pub(crate) fn error_value(error: &(dyn Error + 'static), causes: usize) -> Value {
    let mut out = Map::new();
    out.insert("type".into(), type_name(error).into());
    out.insert("message".into(), text(format_args!("{error}")).into());
    if let Some(cause) = error.source().filter(|_| causes < MAX_CAUSES) {
        out.insert("cause".into(), error_value(cause, causes + 1));
    }
    out.into()
}

/// The start of the Debug form, which is the type or variant name for derived implementations.
/// A trait object does not know its type name.
fn type_name(error: &(dyn Error + 'static)) -> String {
    let debug = text(format_args!("{error:?}"));
    let name: String = debug.chars().take_while(|c| c.is_alphanumeric() || *c == '_' || *c == ':').collect();
    if name.is_empty() {
        "Error".into()
    } else {
        name
    }
}

/// `to_string` panics when a Display implementation fails, this keeps what was written.
pub(crate) fn text(args: fmt::Arguments) -> String {
    let mut out = String::new();
    let _ = out.write_fmt(args);
    out
}

impl From<()> for Fields {
    fn from(_: ()) -> Self {
        Fields::new()
    }
}

impl From<Map<String, Value>> for Fields {
    fn from(map: Map<String, Value>) -> Self {
        Fields(map)
    }
}

/// An object gives its members, null gives nothing, any other value goes under the key `value`.
impl From<Value> for Fields {
    fn from(value: Value) -> Self {
        match value {
            Value::Object(map) => Fields(map),
            Value::Null => Fields::new(),
            other => Fields::new().set("value", other),
        }
    }
}

/// A value for [`Fields::set`].
pub trait IntoField {
    /// Converts to JSON.
    fn into_field(self) -> Value;
}

macro_rules! via_from {
    ($($t:ty),*) => {$(
        impl IntoField for $t {
            fn into_field(self) -> Value {
                Value::from(self)
            }
        }
    )*};
}
via_from!(Value, bool, i8, i16, i32, i64, isize, u16, u32, u64, usize, &str, String, Map<String, Value>);

impl IntoField for f64 {
    fn into_field(self) -> Value {
        if self.is_nan() {
            "NaN".into()
        } else if self.is_infinite() {
            if self > 0.0 { "Infinity" } else { "-Infinity" }.into()
        } else {
            self.into()
        }
    }
}

impl IntoField for f32 {
    fn into_field(self) -> Value {
        // Through text, so that 0.1 stays 0.1.
        self.to_string().parse::<f64>().unwrap_or(f64::from(self)).into_field()
    }
}

impl IntoField for i128 {
    fn into_field(self) -> Value {
        match (i64::try_from(self), u64::try_from(self)) {
            (Ok(n), _) => n.into(),
            (_, Ok(n)) => n.into(),
            _ => self.to_string().into(),
        }
    }
}

impl IntoField for u128 {
    fn into_field(self) -> Value {
        u64::try_from(self).map_or_else(|_| self.to_string().into(), Value::from)
    }
}

impl IntoField for SystemTime {
    fn into_field(self) -> Value {
        rfc3339(self).into()
    }
}

impl IntoField for &[u8] {
    fn into_field(self) -> Value {
        format!("[{} bytes]", self.len()).into()
    }
}

impl IntoField for Vec<u8> {
    fn into_field(self) -> Value {
        self.as_slice().into_field()
    }
}

impl IntoField for Fields {
    fn into_field(self) -> Value {
        Value::Object(self.0)
    }
}

impl<T: IntoField> IntoField for Option<T> {
    fn into_field(self) -> Value {
        self.map_or(Value::Null, T::into_field)
    }
}

impl<T: IntoField> IntoField for Vec<T> {
    fn into_field(self) -> Value {
        self.into_iter().map(T::into_field).collect()
    }
}
