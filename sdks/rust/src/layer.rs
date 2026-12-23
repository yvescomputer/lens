use std::error::Error;
use std::fmt::Debug;

use serde_json::Value;
use tracing_core::field::{Field, Visit};
use tracing_core::span::{Attributes, Id, Record};
use tracing_core::{Event, Metadata, Subscriber};
use tracing_subscriber::layer::Context;
use tracing_subscriber::registry::LookupSpan;

use crate::fields::{error_value, text};
use crate::{Fields, IntoField, Level, Logger};

/// A `tracing_subscriber` layer that sends events to Lens, see [`Logger::layer`].
pub struct Layer {
    log: Logger,
}

impl Logger {
    /// A layer for `tracing_subscriber::registry()`.
    ///
    /// Each event carries its own fields, those of all spans around it, `target`, and `span` (the innermost
    /// span's name). Without a token the layer does nothing, so that it can sit next to a console layer.
    ///
    /// ```no_run
    /// use tracing_subscriber::prelude::*;
    /// let log = lens_logs::Logger::from_env();
    /// tracing_subscriber::registry().with(log.layer()).init();
    /// tracing::info!(user_id = 42, "user signed in");
    /// log.close();
    /// ```
    pub fn layer(&self) -> Layer {
        Layer { log: self.clone() }
    }
}

struct SpanFields(Fields);

impl<S: Subscriber + for<'a> LookupSpan<'a>> tracing_subscriber::Layer<S> for Layer {
    fn enabled(&self, _: &Metadata<'_>, _: Context<'_, S>) -> bool {
        true // the level is checked per event, returning false here would silence the other layers too
    }

    fn on_new_span(&self, attrs: &Attributes<'_>, id: &Id, ctx: Context<'_, S>) {
        if let Some(span) = ctx.span(id) {
            let mut visitor = Visitor::default();
            attrs.record(&mut visitor);
            span.extensions_mut().insert(SpanFields(visitor.all()));
        }
    }

    fn on_record(&self, id: &Id, values: &Record<'_>, ctx: Context<'_, S>) {
        if let Some(span) = ctx.span(id) {
            let mut visitor = Visitor::default();
            values.record(&mut visitor);
            if let Some(SpanFields(fields)) = span.extensions_mut().get_mut() {
                fields.extend(visitor.all());
            }
        }
    }

    fn on_event(&self, event: &Event<'_>, ctx: Context<'_, S>) {
        let level = match *event.metadata().level() {
            tracing_core::Level::TRACE => Level::Trace,
            tracing_core::Level::DEBUG => Level::Debug,
            tracing_core::Level::INFO => Level::Info,
            tracing_core::Level::WARN => Level::Warn,
            tracing_core::Level::ERROR => Level::Error,
        };
        if self.log.core.transport.is_none() || !self.log.enabled(level) {
            return;
        }
        let mut context = Fields::new().set("target", event.metadata().target());
        for span in ctx.event_scope(event).into_iter().flatten().collect::<Vec<_>>().into_iter().rev() {
            context = context.set("span", span.name());
            if let Some(SpanFields(fields)) = span.extensions().get() {
                context.extend(fields.clone());
            }
        }
        let mut visitor = Visitor::default();
        event.record(&mut visitor);
        self.log.write(level, &visitor.message, context, visitor.fields);
    }
}

#[derive(Default)]
struct Visitor {
    fields: Fields,
    message: String,
}

impl Visitor {
    fn put(&mut self, field: &Field, value: impl IntoField) {
        match (field.name(), value.into_field()) {
            ("message", Value::String(s)) => self.message = s,
            ("message", other) => self.message = other.to_string(),
            (name, value) => {
                self.fields.0.insert(name.to_owned(), value);
            }
        }
    }

    /// The fields of a span, where `message` has no special meaning.
    fn all(self) -> Fields {
        if self.message.is_empty() {
            self.fields
        } else {
            self.fields.set("message", self.message)
        }
    }
}

impl Visit for Visitor {
    fn record_debug(&mut self, field: &Field, value: &dyn Debug) {
        self.put(field, text(format_args!("{value:?}")));
    }

    fn record_str(&mut self, field: &Field, value: &str) {
        self.put(field, value);
    }

    fn record_bool(&mut self, field: &Field, value: bool) {
        self.put(field, value);
    }

    fn record_i64(&mut self, field: &Field, value: i64) {
        self.put(field, value);
    }

    fn record_u64(&mut self, field: &Field, value: u64) {
        self.put(field, value);
    }

    fn record_i128(&mut self, field: &Field, value: i128) {
        self.put(field, value);
    }

    fn record_u128(&mut self, field: &Field, value: u128) {
        self.put(field, value);
    }

    fn record_f64(&mut self, field: &Field, value: f64) {
        self.put(field, value);
    }

    fn record_bytes(&mut self, field: &Field, value: &[u8]) {
        self.put(field, value);
    }

    fn record_error(&mut self, field: &Field, value: &(dyn Error + 'static)) {
        self.put(field, error_value(value, 0));
    }
}
