// Kalico — ATS-proof resume template.
//
// Rules this template keeps (documentation §5.5):
//   - single column; no tables, icons, images or progress bars;
//   - plain-text contact line ("Email: ...", "GitHub: ..."), never icon fonts;
//   - every word extractable by `pdftotext`; final PDF under 2.5 MB.
//
// internal/resume copies this file next to a data.json with the tailored
// content (see resume.Data) and runs `typst compile`. Edit the styling freely;
// keep the field names.

#let data = json("data.json")
#let get(dict, key) = {
  let v = dict.at(key, default: "")
  if v == none { "" } else { v }
}
#let items(dict, key) = {
  let v = dict.at(key, default: ())
  if v == none { () } else { v }
}

#set document(title: data.name + " - Resume", author: data.name)
#set page(paper: data.at("paper", default: "a4"), margin: (x: 1.6cm, y: 1.4cm))
#set text(font: ("Helvetica Neue", "Helvetica", "Arial", "Liberation Sans", "DejaVu Sans"), size: 10pt, lang: "en")
#set par(justify: false, leading: 0.55em)
#show link: it => it

// A heading never ends a page: the sticky block moves with what follows it.
#let section(title) = {
  v(0.7em)
  block(sticky: true, below: 0.6em, {
    text(size: 11pt, weight: "bold", upper(title))
    v(-0.45em)
    line(length: 100%, stroke: 0.5pt)
  })
}

// Header
#text(size: 18pt, weight: "bold", data.name)
#linebreak()
#text(size: 12pt, data.headline)
#linebreak()
#{
  let c = data.contact
  let parts = ()
  if get(c, "email") != "" { parts.push("Email: " + c.email) }
  if get(c, "phone") != "" { parts.push("Phone: " + c.phone) }
  if get(c, "location") != "" { parts.push("Location: " + c.location) }
  parts.join("  |  ")
}
#linebreak()
#{
  let c = data.contact
  let parts = ()
  if get(c, "linkedin") != "" { parts.push("LinkedIn: " + c.linkedin) }
  if get(c, "github") != "" { parts.push("GitHub: " + c.github) }
  if get(c, "portfolio") != "" { parts.push("Portfolio: " + c.portfolio) }
  parts.join("  |  ")
}

#if get(data, "summary") != "" {
  section("Summary")
  data.summary
}

#if items(data, "skills").len() > 0 {
  section("Skills")
  items(data, "skills").join(", ")
}

#if items(data, "experience").len() > 0 {
  section("Experience")
  for e in items(data, "experience") {
    text(weight: "bold", e.title)
    [ — ]
    e.company
    if get(e, "location") != "" { [ (] + e.location + [)] }
    h(1fr)
    e.dates
    if items(e, "bullets").len() > 0 {
      list(tight: true, ..items(e, "bullets"))
    } else {
      linebreak()
    }
    v(0.35em)
  }
}

#if items(data, "projects").len() > 0 {
  section("Projects")
  for p in items(data, "projects") {
    text(weight: "bold", p.name)
    if get(p, "role") != "" { [ — ] + p.role }
    if get(p, "platforms") != "" { [ · ] + p.platforms }
    h(1fr)
    get(p, "dates")
    linebreak()
    p.summary
    if get(p, "url") != "" {
      linebreak()
      p.url
    }
    v(0.35em)
  }
}

#if items(data, "education").len() > 0 {
  section("Education")
  for ed in items(data, "education") {
    text(weight: "bold", ed.degree)
    [ — ]
    ed.institution
    h(1fr)
    ed.dates
    linebreak()
  }
}

#if items(data, "awards").len() > 0 {
  section("Awards")
  list(tight: true, ..items(data, "awards"))
}

#if items(data, "volunteering").len() > 0 {
  section("Leadership & Volunteering")
  for v in items(data, "volunteering") {
    text(weight: "bold", v.role)
    [ — ]
    v.organization
    h(1fr)
    v.dates
    linebreak()
  }
}

#if items(data, "languages").len() > 0 {
  section("Languages")
  items(data, "languages").join(", ")
}

#if items(data, "certifications").len() > 0 {
  section("Certifications")
  items(data, "certifications").join(", ")
}
