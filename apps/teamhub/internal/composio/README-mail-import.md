# Mail import body limits

Imported mail selects readable plain-text parts before falling back to HTML
text. Parts retain their message order and are separated by blank lines.

The message body byte budget applies to the complete selected body, including
those separators. Truncation stops at a UTF-8 character boundary and marks the
imported message as truncated. An oversized HTML alternative does not mark a
complete selected plain-text body as truncated.
