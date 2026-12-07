package ru.tayga.workspace;

import java.io.ByteArrayInputStream;
import java.io.ByteArrayOutputStream;
import java.io.IOException;
import java.io.StringReader;
import java.nio.charset.StandardCharsets;
import java.util.ArrayList;
import java.util.Collections;
import java.util.LinkedHashMap;
import java.util.List;
import java.util.Locale;
import java.util.Map;
import java.util.zip.ZipEntry;
import java.util.zip.ZipInputStream;
import java.util.zip.ZipOutputStream;
import javax.xml.parsers.DocumentBuilderFactory;
import javax.xml.transform.TransformerFactory;
import javax.xml.transform.dom.DOMSource;
import javax.xml.transform.stream.StreamResult;
import org.w3c.dom.Document;
import org.w3c.dom.Element;
import org.w3c.dom.NodeList;
import org.xml.sax.InputSource;
import org.xml.sax.SAXException;

final class OfficeDocument {
    private static final String WORD = "http://schemas.openxmlformats.org/wordprocessingml/2006/main";
    private static final String SHEET = "http://schemas.openxmlformats.org/spreadsheetml/2006/main";
    private static final String DRAW = "http://schemas.openxmlformats.org/drawingml/2006/main";
    private static final String REL = "http://schemas.openxmlformats.org/officeDocument/2006/relationships";
    private static final String XML = "http://www.w3.org/XML/1998/namespace";
    private static final int MAX_EXPANDED = 48 * 1024 * 1024;
    private static final int MAX_ARCHIVE = 12 * 1024 * 1024;
    private final Map<String, byte[]> archive;
    private final Map<String, Document> changed = new LinkedHashMap<>();
    final List<Section> sections = new ArrayList<>();
    final boolean signed;

    record Section(String title, List<Field> fields) {}

    private OfficeDocument(Map<String, byte[]> archive) {
        this.archive = archive;
        signed = archive.keySet().stream().anyMatch(key -> key.startsWith("_xmlsignatures/"));
    }

    static boolean supports(String name) {
        return name.toLowerCase(Locale.ROOT).matches(".*\\.(docx|xlsx|pptx)");
    }

    static OfficeDocument open(String name, byte[] raw) throws Exception {
        var archive = new LinkedHashMap<String, byte[]>();
        int total = 0;
        byte[] buffer = new byte[8192];
        try (var zip = new ZipInputStream(new ByteArrayInputStream(raw))) {
            ZipEntry entry;
            while ((entry = zip.getNextEntry()) != null) {
                String path = entry.getName();
                if (archive.size() >= 3500 || path.length() > 1024 || path.startsWith("/") ||
                        path.contains("\\") || List.of(path.split("/")).contains("..") || archive.containsKey(path)) {
                    throw new IOException("Invalid Office archive");
                }
                var part = new ByteArrayOutputStream();
                int count;
                while ((count = zip.read(buffer)) != -1) {
                    total += count;
                    if (total > MAX_EXPANDED) throw new IOException("Office archive is too large");
                    part.write(buffer, 0, count);
                }
                archive.put(path, part.toByteArray());
            }
        }
        if (!archive.containsKey("[Content_Types].xml")) throw new IOException("Not an Office document");
        var document = new OfficeDocument(archive);
        String lower = name.toLowerCase(Locale.ROOT);
        if (lower.endsWith(".docx")) document.paragraphs("word/document.xml", "Документ", WORD);
        else if (lower.endsWith(".pptx")) document.slides();
        else if (lower.endsWith(".xlsx")) document.sheets();
        else throw new IOException("Unsupported Office format");
        if (document.sections.isEmpty()) throw new IOException("No supported Office parts");
        return document;
    }

    private void slides() throws Exception {
        String manifest = "ppt/presentation.xml";
        var relation = relationships("ppt/_rels/presentation.xml.rels", "ppt");
        var presentation = parse(manifest);
        NodeList slides = presentation.getElementsByTagNameNS("*", "sldId");
        for (int i = 0; i < slides.getLength(); i++) {
            var slide = (Element) slides.item(i);
            String target = relation.get(slide.getAttributeNS(REL, "id"));
            if (target != null && target.matches("ppt/slides/[^/]+\\.xml")) paragraphs(target, "Слайд " + (i + 1), DRAW);
        }
    }

    private void sheets() throws Exception {
        var relation = relationships("xl/_rels/workbook.xml.rels", "xl");
        Document workbook = parse("xl/workbook.xml");
        List<String> shared = new ArrayList<>();
        if (archive.containsKey("xl/sharedStrings.xml")) {
            NodeList entries = parse("xl/sharedStrings.xml").getElementsByTagNameNS(SHEET, "si");
            for (int i = 0; i < entries.getLength(); i++) shared.add(join(texts((Element) entries.item(i), SHEET)));
        }
        NodeList sheets = workbook.getElementsByTagNameNS(SHEET, "sheet");
        for (int i = 0; i < sheets.getLength(); i++) {
            var sheet = (Element) sheets.item(i);
            String target = relation.get(sheet.getAttributeNS(REL, "id"));
            if (target == null || !target.matches("xl/worksheets/[^/]+\\.xml")) continue;
            Document xml = parse(target);
            var fields = new ArrayList<Field>();
            NodeList cells = xml.getElementsByTagNameNS(SHEET, "c");
            for (int k = 0; k < cells.getLength(); k++) {
                var cell = (Element) cells.item(k);
                String coordinate = cell.getAttribute("r");
                if (coordinate.isEmpty()) continue;
                String type = cell.getAttribute("t");
                Element val = first(cell, SHEET, "v");
                Element formula = first(cell, SHEET, "f");
                String value = val == null ? "" : val.getTextContent();
                if (formula != null) {
                    fields.add(new Field(coordinate, "=" + formula.getTextContent(), false, null));
                    continue;
                }
                if ("s".equals(type)) {
                    try { value = shared.get(Integer.parseInt(value)); }
                    catch (RuntimeException e) { throw new IOException("Invalid shared string index", e); }
                } else if ("inlineStr".equals(type)) value = join(texts(cell, SHEET));
                boolean supported = type.isEmpty() || List.of("n", "s", "inlineStr", "str").contains(type);
                String part = target;
                fields.add(new Field(coordinate, value, supported && !signed, updated -> {
                    replaceCell(cell, type, updated);
                    changed.put(part, xml);
                }));
            }
            sections.add(new Section(sheet.getAttribute("name"), Collections.unmodifiableList(fields)));
        }
    }

    private void paragraphs(String part, String label, String namespace) throws Exception {
        Document xml = parse(part);
        var fields = new ArrayList<Field>();
        NodeList paragraphs = xml.getElementsByTagNameNS(namespace, "p");
        for (int i = 0; i < paragraphs.getLength(); i++) {
            var paragraph = (Element) paragraphs.item(i);
            var nodes = texts(paragraph, namespace);
            if (nodes.isEmpty()) continue;
            fields.add(new Field(String.valueOf(i + 1), join(nodes), !signed, updated -> {
                writeRuns(nodes, updated);
                changed.put(part, xml);
            }));
        }
        sections.add(new Section(label, Collections.unmodifiableList(fields)));
    }

    private Map<String, String> relationships(String path, String base) throws Exception {
        NodeList rows = parse(path).getElementsByTagNameNS("*", "Relationship");
        var targets = new LinkedHashMap<String, String>();
        for (int i = 0; i < rows.getLength(); i++) {
            var row = (Element) rows.item(i);
            if ("External".equals(row.getAttribute("TargetMode"))) continue;
            String target = row.getAttribute("Target");
            if (target.contains("..") || target.contains(":")) continue;
            targets.put(row.getAttribute("Id"), target.startsWith("/") ? target.substring(1) : base + "/" + target);
        }
        return targets;
    }

    private Document parse(String part) throws Exception {
        byte[] raw = archive.get(part);
        if (raw == null) throw new IOException("Missing Office document part");
        boolean utf16 = raw.length >= 2 && ((raw[0] == -1 && raw[1] == -2) || (raw[0] == -2 && raw[1] == -1));
        String xml = new String(raw, utf16 ? StandardCharsets.UTF_16 : StandardCharsets.UTF_8);
        if (xml.startsWith("\ufeff")) xml = xml.substring(1);
        if (xml.contains("<!DOCTYPE") || xml.contains("<!ENTITY") || xml.indexOf('\0') >= 0) {
            throw new IOException("Unsupported Office XML declarations");
        }
        var factory = DocumentBuilderFactory.newInstance();
        factory.setNamespaceAware(true);
        factory.setExpandEntityReferences(false);
        var parser = factory.newDocumentBuilder();
        parser.setEntityResolver((publicId, systemId) -> { throw new SAXException("External entities are disabled"); });
        return parser.parse(new InputSource(new StringReader(xml)));
    }

    private static Element first(Element element, String namespace, String name) {
        return (Element) element.getElementsByTagNameNS(namespace, name).item(0);
    }

    private static List<Element> texts(Element element, String namespace) {
        NodeList rows = element.getElementsByTagNameNS(namespace, "t");
        var result = new ArrayList<Element>();
        for (int i = 0; i < rows.getLength(); i++) result.add((Element) rows.item(i));
        return result;
    }

    private static String join(List<Element> nodes) {
        var result = new StringBuilder();
        for (Element node : nodes) result.append(node.getTextContent());
        return result.toString();
    }

    private static void writeRuns(List<Element> nodes, String value) {
        int offset = 0;
        for (int i = 0; i < nodes.size(); i++) {
            Element node = nodes.get(i);
            int take = i == nodes.size() - 1 ? value.length() - offset : Math.min(node.getTextContent().length(), value.length() - offset);
            if (take > 0 && offset + take < value.length() && Character.isHighSurrogate(value.charAt(offset + take - 1))) take++;
            writeText(node, value.substring(offset, offset + take));
            offset += take;
        }
    }

    private static void writeText(Element node, String value) {
        node.setTextContent(value);
        if (!value.equals(value.trim())) node.setAttributeNS(XML, "xml:space", "preserve");
    }

    private static void replaceCell(Element cell, String type, String value) {
        for (String name : List.of("v", "is")) {
            Element old = first(cell, SHEET, name);
            if (old != null && old.getParentNode() == cell) cell.removeChild(old);
        }
        boolean numeric = (type.isEmpty() || "n".equals(type)) && value.matches("[-+]?(?:[0-9]+(?:\\.[0-9]*)?|\\.[0-9]+)(?:[eE][-+]?[0-9]+)?");
        var doc = cell.getOwnerDocument();
        Element inserted;
        if (numeric) {
            cell.setAttribute("t", "n");
            inserted = doc.createElementNS(SHEET, "v");
            inserted.setTextContent(value);
        } else {
            cell.setAttribute("t", "inlineStr");
            inserted = doc.createElementNS(SHEET, "is");
            Element text = doc.createElementNS(SHEET, "t");
            writeText(text, value);
            inserted.appendChild(text);
        }
        Element ext = first(cell, SHEET, "extLst");
        if (ext != null && ext.getParentNode() == cell) cell.insertBefore(inserted, ext);
        else cell.appendChild(inserted);
    }

    byte[] save() throws Exception {
        var result = new ByteArrayOutputStream();
        try (var output = new ZipOutputStream(result)) {
            for (var entry : archive.entrySet()) {
                output.putNextEntry(new ZipEntry(entry.getKey()));
                Document document = changed.get(entry.getKey());
                if (document == null) output.write(entry.getValue());
                else TransformerFactory.newInstance().newTransformer().transform(new DOMSource(document), new StreamResult(output));
                output.closeEntry();
                if (result.size() > MAX_ARCHIVE) throw new IOException("Saved document is too large");
            }
        }
        return result.toByteArray();
    }

    static final class Field {
        final String label;
        final boolean editable;
        private String text;
        private final java.util.function.Consumer<String> update;

        Field(String label, String text, boolean editable, java.util.function.Consumer<String> update) {
            this.label = label;
            this.text = text;
            this.editable = editable;
            this.update = update;
        }

        String value() { return text; }

        void set(String value) {
            if (!editable || value.equals(text)) return;
            update.accept(value);
            text = value;
        }
    }
}
